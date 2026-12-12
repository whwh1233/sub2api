package service

import (
	"strings"
	"testing"
)

func TestUpstreamBillingNameBase(t *testing.T) {
	cases := map[string]string{
		"https://aimoniker.top":              "https://aimoniker.top",
		"https://aimoniker.top  smart 008":   "https://aimoniker.top  smart 008",
		"ultra fast":                         "ultra fast",
		"newtoken · Seedance 2.5":            "newtoken · Seedance 2.5",
		"生图4k":                               "生图4k",
		"ClaudeCode-Max 20X":                 "ClaudeCode-Max 20X",
		"OpenAI Pro 5x":                      "OpenAI Pro 5x",
		"aimoniker 0.15x":                    "aimoniker",
		"aimoniker-0.15X":                    "aimoniker",
		"aimoniker x0.15":                    "aimoniker",
		"aimoniker 0.15倍":                    "aimoniker",
		"aimoniker 倍率0.15":                   "aimoniker",
		"aimoniker 倍率: 2":                    "aimoniker",
		"aimoniker rate=1.2x":                "aimoniker",
		"corporate 2":                        "corporate 2",
		"kiro 1x":                            "kiro",
		"aimoniker | 0.15x | 7天 +¥280":       "aimoniker",
		"aimoniker 0.18x | 0.15x | 7天 -¥3.5": "aimoniker",
		"aimoniker | 0.15x | 7天 +¥1 | 0.15x | 7天 +¥2": "aimoniker",
	}
	for in, want := range cases {
		if got := upstreamBillingNameBase(in); got != want {
			t.Errorf("upstreamBillingNameBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUpstreamBillingNameStripManagedKeepsAdminRate(t *testing.T) {
	if got := upstreamBillingNameStripManaged("aimoniker 0.15x | 0.15x | 7天 +¥3"); got != "aimoniker 0.15x" {
		t.Fatalf("got %q", got)
	}
}

func TestBuildUpstreamBillingName(t *testing.T) {
	cases := []struct {
		base   string
		rate   float64
		profit float64
		want   string
	}{
		{"aimoniker", 0.15, 279.89, "aimoniker | 0.15x | 7天 +¥280"},
		{"aimoniker", 0.06, 3.46, "aimoniker | 0.06x | 7天 +¥3.5"},
		{"relay", 1, -35.4, "relay | 1x | 7天 -¥35.4"},
		{"relay", 0.13, -0.01, "relay | 0.13x | 7天 +¥0"},
		{"big", 0.9, -12345.6, "big | 0.9x | 7天 -¥12346"},
		{"", 0.3, 0, "account-7 | 0.3x | 7天 +¥0"},
	}
	for _, c := range cases {
		if got := buildUpstreamBillingName(c.base, 7, c.rate, c.profit); got != c.want {
			t.Errorf("build(%q,%v,%v) = %q, want %q", c.base, c.rate, c.profit, got, c.want)
		}
	}
}

func TestBuildUpstreamBillingNameFitsColumnAndRoundTrips(t *testing.T) {
	base := strings.Repeat("长名字", 40)
	got := buildUpstreamBillingName(base, 9, 0.15, -1234)
	if len(got) > upstreamBillingNameMaxBytes {
		t.Fatalf("name is %d bytes: %q", len(got), got)
	}
	if !strings.HasSuffix(got, " | 0.15x | 7天 -¥1234") {
		t.Fatalf("suffix lost: %q", got)
	}
	again := buildUpstreamBillingName(upstreamBillingNameBase(got), 9, 0.15, -1234)
	if again != got {
		t.Fatalf("not idempotent: %q vs %q", again, got)
	}
}
