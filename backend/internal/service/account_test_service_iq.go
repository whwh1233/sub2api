package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
)

// OpenAIRawPromptResult holds the raw text and metadata returned by a single
// direct prompt call against an OpenAI / ChatGPT Codex account.
type OpenAIRawPromptResult struct {
	RawOutput     string
	ResponseModel string
}

// RunOpenAIRawPrompt sends a single user prompt directly to an OpenAI / Codex
// account WITHOUT injecting any built-in skill or default system instructions.
// For ChatGPT Codex OAuth accounts, top-level "instructions" is set to ""
// (empty string) as required by the upstream wire format.
func (s *AccountTestService) RunOpenAIRawPrompt(
	ctx context.Context,
	account *Account,
	modelID string,
	prompt string,
) (*OpenAIRawPromptResult, error) {
	if account == nil {
		return nil, errors.New("account is nil")
	}
	testModelID := strings.TrimSpace(modelID)
	if testModelID == "" {
		testModelID = openai.DefaultTestModel
	}
	testModelID = account.GetMappedModel(testModelID)

	credentialAccount := account
	if account.IsCredentialShadow() {
		resolved, err := resolveCredentialAccount(ctx, s.accountRepo, account)
		if err != nil {
			return nil, err
		}
		credentialAccount = resolved
	}

	var authToken string
	var apiURL string
	var isOAuth bool

	if credentialAccount.IsOAuth() {
		isOAuth = true
		if !credentialAccount.IsOpenAIAgentIdentity() {
			authToken = credentialAccount.GetOpenAIAccessToken()
		}
		if authToken == "" && !credentialAccount.IsOpenAIAgentIdentity() {
			return nil, errors.New("no access token available")
		}
		apiURL = chatgptCodexAPIURL
	} else if credentialAccount.Type == "apikey" {
		authToken = credentialAccount.GetOpenAIProtocolAPIKey()
		if authToken == "" {
			return nil, errors.New("no API key available")
		}
		baseURL := credentialAccount.GetOpenAIBaseURL()
		if baseURL == "" {
			baseURL = "https://api.openai.com"
		}
		normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
		if err != nil {
			return nil, fmt.Errorf("invalid base URL: %w", err)
		}
		if !openai_compat.ShouldUseResponsesAPI(account.Extra) {
			return nil, errors.New("account does not support Responses API")
		}
		apiURL = buildOpenAIResponsesURLForPlatform(credentialAccount.Platform, normalizedBaseURL)
	} else {
		return nil, fmt.Errorf("unsupported account type: %s", account.Type)
	}

	upstreamModelID := testModelID
	if isOAuth {
		upstreamModelID = normalizeOpenAIModelForUpstream(credentialAccount, testModelID)
	}
	officialAPIKey := credentialAccount.IsOpenAIApiKey() && isOfficialOpenAIModelsBaseURL(apiURL)

	payload := map[string]any{
		"model": upstreamModelID,
		"input": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type": "input_text",
						"text": prompt,
					},
				},
			},
		},
		"stream": true,
	}
	if isOAuth {
		payload["store"] = false
		// Explicitly empty: do NOT inject any built-in skill or default Codex instructions.
		payload["instructions"] = ""
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	req.Header.Set("Content-Type", "application/json")
	if !isOAuth && !officialAPIKey {
		applyOpenAICodexProbeHeaders(req.Header)
	}
	if credentialAccount.IsOpenAIAgentIdentity() {
		authHeaders, authErr := buildAgentIdentityAuthenticationHeaders(ctx, s.accountRepo, s.agentIdentityWS, &s.agentIdentityTaskMu, credentialAccount)
		if authErr != nil {
			return nil, fmt.Errorf("build agent identity auth: %w", authErr)
		}
		for key, values := range authHeaders {
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
	} else {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}

	if isOAuth {
		req.Host = "chatgpt.com"
		req.Header.Set("accept", "text/event-stream")
		req.Header.Set("OpenAI-Beta", "responses=experimental")
		canonical := resolveCodexOutboundIdentity("")
		req.Header.Set("Originator", canonical.originator)
		if customUA := strings.TrimSpace(credentialAccount.GetOpenAIUserAgent()); customUA != "" {
			req.Header.Set("User-Agent", customUA)
		} else {
			req.Header.Set("User-Agent", canonical.userAgent)
		}
		setOpenAIChatGPTAccountHeaders(req.Header, credentialAccount)
		enforceCodexIdentityHeadersWithUA(req.Header, credentialAccount.GetOpenAIUserAgent())
	}

	credentialAccount.ApplyHeaderOverrides(req.Context(), req.Header)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	resp, err := s.doOpenAIAccountTestUpstream(req, proxyURL, account, true)
	if err != nil {
		return nil, fmt.Errorf("upstream request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if isOAuth && s.accountRepo != nil {
		if updates, probeErr := extractOpenAICodexProbeUpdates(resp); probeErr == nil && len(updates) > 0 {
			_ = s.accountRepo.UpdateExtra(ctx, account.ID, updates)
			mergeAccountExtra(account, updates)
		}
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		body = redactAgentIdentitySensitiveBodyForAccount(ctx, s.accountRepo, credentialAccount, body)
		if !agentIdentityTaskRecoveryWasTried(ctx) && credentialAccount.IsOpenAIAgentIdentity() && isAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, body) {
			expectedTaskID := credentialAccount.GetCredential("task_id")
			if recErr := ensureAgentIdentityTaskForAccount(ctx, s.accountRepo, s.agentIdentityWS, &s.agentIdentityTaskMu, credentialAccount, expectedTaskID); recErr != nil {
				return nil, fmt.Errorf("agent identity task recovery failed: %w", recErr)
			}
			return s.RunOpenAIRawPrompt(markAgentIdentityTaskRecoveryTried(ctx), account, modelID, prompt)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			s.reconcileOpenAI429State(ctx, account, resp.Header, body)
		}
		return nil, fmt.Errorf("upstream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	return parseOpenAIResponsesSSE(resp.Body)
}

func parseOpenAIResponsesSSE(body io.Reader) (*OpenAIRawPromptResult, error) {
	reader := bufio.NewReaderSize(body, 64*1024)
	var out strings.Builder
	var responseModel string
	var fallbackOutput string
	seenCompleted := false

	for {
		lineBytes, err := reader.ReadBytes('\n')
		if len(lineBytes) > 0 {
			line := strings.TrimSpace(string(lineBytes))
			if line != "" && sseDataPrefix.MatchString(line) {
				jsonStr := strings.TrimSpace(sseDataPrefix.ReplaceAllString(line, ""))
				if jsonStr == "[DONE]" {
					break
				}
				var data map[string]any
				if json.Unmarshal([]byte(jsonStr), &data) == nil {
					eventType, _ := data["type"].(string)
					switch eventType {
					case "response.created", "response.in_progress":
						if respObj, ok := data["response"].(map[string]any); ok {
							if m, ok := respObj["model"].(string); ok && strings.TrimSpace(m) != "" {
								responseModel = strings.TrimSpace(m)
							}
						}
					case "response.output_text.delta":
						if delta, ok := data["delta"].(string); ok && delta != "" {
							out.WriteString(delta)
						}
					case "response.output_text.done":
						if out.Len() == 0 {
							if text, ok := data["text"].(string); ok && text != "" {
								fallbackOutput = text
							}
						}
					case "response.completed", "response.done":
						seenCompleted = true
						if respObj, ok := data["response"].(map[string]any); ok {
							if m, ok := respObj["model"].(string); ok && strings.TrimSpace(m) != "" {
								responseModel = strings.TrimSpace(m)
							}
							if out.Len() == 0 && fallbackOutput == "" {
								fallbackOutput = extractResponsesOutputText(respObj)
							}
						}
					case "response.failed":
						errMsg := "upstream response.failed"
						if respObj, ok := data["response"].(map[string]any); ok {
							if errObj, ok := respObj["error"].(map[string]any); ok {
								if msg, ok := errObj["message"].(string); ok && msg != "" {
									errMsg = msg
								}
							}
						}
						return nil, errors.New(errMsg)
					case "error":
						errMsg := "upstream stream error"
						if errObj, ok := data["error"].(map[string]any); ok {
							if msg, ok := errObj["message"].(string); ok && msg != "" {
								errMsg = msg
							}
						} else if msg, ok := data["message"].(string); ok && msg != "" {
							errMsg = msg
						}
						return nil, errors.New(errMsg)
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read stream: %w", err)
		}
	}

	raw := out.String()
	if raw == "" {
		raw = fallbackOutput
	}
	if !seenCompleted && strings.TrimSpace(raw) == "" {
		return nil, errors.New("stream ended before response.completed with empty output")
	}

	return &OpenAIRawPromptResult{
		RawOutput:     raw,
		ResponseModel: responseModel,
	}, nil
}

func extractResponsesOutputText(respObj map[string]any) string {
	outputItems, ok := respObj["output"].([]any)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, rawItem := range outputItems {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		contents, ok := item["content"].([]any)
		if !ok {
			continue
		}
		for _, rawContent := range contents {
			content, ok := rawContent.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := content["text"].(string); ok && text != "" {
				sb.WriteString(text)
			}
		}
	}
	return sb.String()
}
