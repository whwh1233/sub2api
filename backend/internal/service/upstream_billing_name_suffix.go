package service

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// After every probe the account name carries a system-managed suffix with the
// current account rate and the trailing 7-day profit, e.g.
//
//	"aimoniker smart 008 | 0.06x | 7天 +¥200"
//
// Everything before the suffix is the admin's own name. Any trailing rate the
// admin typed into that name (0.15x, x0.15, 0.15倍, 倍率0.15) is dropped so
// the rate is never shown twice.
const (
	upstreamBillingNameSuffixSeparator = " | "
	upstreamBillingNameProfitWindow    = 7 * 24 * time.Hour
	upstreamBillingNameProfitLabel     = "7天"
	// ent validates accounts.name with MaxLen(100), which counts bytes.
	upstreamBillingNameMaxBytes = 100
	upstreamBillingNameTimeout  = 10 * time.Second
)

type upstreamBillingNameSuffixStore interface {
	SumAccountProfitSince(ctx context.Context, accountID int64, since time.Time) (float64, error)
	UpdateAccountNameIfMatch(ctx context.Context, accountID int64, expected, name string) (bool, error)
}

var (
	// The managed suffix, anchored at the end. The sign may be ASCII or a
	// typographic minus so a hand-edited suffix is still recognized.
	reUpstreamBillingManagedSuffix = regexp.MustCompile(
		`\s*\|\s*[0-9]+(?:\.[0-9]+)?\s*x\s*\|\s*7天\s*[+\-−]?\s*¥\s*[0-9]+(?:\.[0-9]+)?\s*$`)
	// "倍率 0.15", "费率:0.2x", "rate=1.2": an explicit label strips any number.
	reUpstreamBillingLabeledRate = regexp.MustCompile(
		`(?i)[\s|/·,，_\-]*(?:倍率|费率|\brate)\s*[:：=]?\s*([0-9]+(?:\.[0-9]+)?)\s*(?:x|×|倍)?\s*$`)
	// "0.15x", "0.15 X", "0.15倍".
	reUpstreamBillingTrailingRate = regexp.MustCompile(
		`(?i)[\s|/·,，_\-]*([0-9]+(?:\.[0-9]+)?)\s*(?:x|×|倍)\s*$`)
	// "x0.15", "×0.15".
	reUpstreamBillingPrefixedRate = regexp.MustCompile(
		`(?i)[\s|/·,，_\-]*(?:x|×)\s*([0-9]+(?:\.[0-9]+)?)\s*$`)
)

// upstreamBillingNameBase removes the managed suffix and any trailing rate the
// admin typed. Unlabeled numbers are only treated as a rate when they look like
// one (a decimal, or 0/1): "Max 20X" or "Pro 5x" name plan sizes, not rates.
func upstreamBillingNameBase(name string) string {
	base := strings.TrimSpace(name)
	for i := 0; i < 4; i++ {
		before := base
		base = strings.TrimSpace(reUpstreamBillingManagedSuffix.ReplaceAllString(base, ""))
		if m := reUpstreamBillingLabeledRate.FindStringSubmatchIndex(base); m != nil {
			base = strings.TrimSpace(base[:m[0]])
		}
		for _, re := range []*regexp.Regexp{reUpstreamBillingTrailingRate, reUpstreamBillingPrefixedRate} {
			if m := re.FindStringSubmatchIndex(base); m != nil && looksLikeRateNumber(base[m[2]:m[3]]) {
				base = strings.TrimSpace(base[:m[0]])
			}
		}
		if base == before {
			break
		}
	}
	return base
}

// upstreamBillingNameStripManaged removes only the system suffix; used when the
// feature is switched off so the admin's own name is restored untouched.
func upstreamBillingNameStripManaged(name string) string {
	base := strings.TrimSpace(name)
	for {
		next := strings.TrimSpace(reUpstreamBillingManagedSuffix.ReplaceAllString(base, ""))
		if next == base {
			return base
		}
		base = next
	}
}

func looksLikeRateNumber(raw string) bool {
	if strings.Contains(raw, ".") {
		return true
	}
	value, err := strconv.Atoi(raw)
	return err == nil && value <= 1
}

func formatUpstreamBillingNameRate(rate float64) string {
	rounded := math.Round(rate*10000) / 10000
	return strconv.FormatFloat(rounded, 'f', -1, 64) + "x"
}

func formatUpstreamBillingNameProfit(profit float64) string {
	sign := "+"
	if profit < 0 {
		sign = "-"
	}
	abs := math.Abs(profit)
	var amount string
	if abs < 100 {
		amount = strconv.FormatFloat(math.Round(abs*10)/10, 'f', -1, 64)
	} else {
		amount = strconv.FormatFloat(math.Round(abs), 'f', 0, 64)
	}
	if amount == "0" {
		sign = "+"
	}
	return sign + "¥" + amount
}

// buildUpstreamBillingName joins the admin's base name with the managed
// suffix, truncating the base (never the suffix) to fit the column limit.
func buildUpstreamBillingName(base string, accountID int64, rate, profit float64) string {
	suffix := upstreamBillingNameSuffixSeparator + formatUpstreamBillingNameRate(rate) +
		upstreamBillingNameSuffixSeparator + upstreamBillingNameProfitLabel + " " + formatUpstreamBillingNameProfit(profit)
	base = strings.TrimSpace(base)
	if base == "" {
		base = fmt.Sprintf("account-%d", accountID)
	}
	budget := upstreamBillingNameMaxBytes - len(suffix)
	for len(base) > budget && base != "" {
		_, size := utf8.DecodeLastRuneInString(base)
		base = strings.TrimSpace(base[:len(base)-size])
	}
	if base == "" {
		base = fmt.Sprintf("#%d", accountID)
	}
	return base + suffix
}

// refreshAccountNameSuffix rewrites the managed name suffix after a probe. It
// is best effort: failures are logged and never affect the probe result.
func (s *UpstreamBillingProbeService) refreshAccountNameSuffix(parent context.Context, accountID int64) {
	store, ok := s.accountRepo.(upstreamBillingNameSuffixStore)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), upstreamBillingNameTimeout)
	defer cancel()

	settings, err := s.getSettings(ctx)
	if err != nil {
		slog.Warn("upstream_billing_name_suffix_settings_failed", "account_id", accountID, "error", err)
		return
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return
	}
	current := account.Name
	var next string
	if !settings.NameSuffixEnabled || !isUpstreamBillingProbeAccount(account) || !upstreamBillingProbeEnabled(account) {
		next = upstreamBillingNameStripManaged(current)
		if next == "" {
			return
		}
	} else {
		profit, err := store.SumAccountProfitSince(ctx, accountID, s.currentTime().Add(-upstreamBillingNameProfitWindow))
		if err != nil {
			slog.Warn("upstream_billing_name_suffix_profit_failed", "account_id", accountID, "error", err)
			return
		}
		next = buildUpstreamBillingName(upstreamBillingNameBase(current), accountID, account.BillingRateMultiplier(), profit)
	}
	if next == current {
		return
	}
	changed, err := store.UpdateAccountNameIfMatch(ctx, accountID, current, next)
	if err != nil {
		slog.Warn("upstream_billing_name_suffix_update_failed", "account_id", accountID, "error", err)
		return
	}
	if changed {
		slog.Info("upstream_billing_name_suffix_updated", "account_id", accountID, "old_name", current, "new_name", next)
	}
}
