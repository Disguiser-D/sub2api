package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
)

// testVolcengineAccountConnection tests Volcengine through the same Kilo Code
// egress shape used by the runtime gateway: OpenAI-compatible Chat Completions
// body, Kilo headers, and the account's resolved TLS fingerprint profile.
func (s *AccountTestService) testVolcengineAccountConnection(c *gin.Context, account *Account, modelID string, prompt string) error {
	ctx := c.Request.Context()

	if account.Type != AccountTypeAPIKey {
		return s.sendErrorAndEnd(c, fmt.Sprintf("Unsupported Volcengine account type: %s", account.Type))
	}
	if account.GetVolcengineAPIKey() == "" {
		return s.sendErrorAndEnd(c, "No API key available")
	}

	requestedModel := strings.TrimSpace(modelID)
	if requestedModel == "" {
		requestedModel = account.GetVolcengineModel()
	}
	if !volcengineAccountSupportsRequestedModel(account, requestedModel) {
		return s.sendErrorAndEnd(c, fmt.Sprintf("Model not supported by this Volcengine account: %s", requestedModel))
	}

	textPrompt := strings.TrimSpace(prompt)
	if textPrompt == "" {
		textPrompt = "hi"
	}

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.Flush()

	upstreamModel := resolveVolcengineUpstreamModel(account, requestedModel)
	content, _ := json.Marshal(textPrompt)
	cc := &apicompat.ChatCompletionsRequest{
		Model: requestedModel,
		Messages: []apicompat.ChatMessage{
			{Role: "user", Content: content},
		},
		Stream: true,
	}

	upstreamReq, _, err := buildVolcengineUpstreamRequest(ctx, c, account, cc, upstreamModel)
	if err != nil {
		return s.sendErrorAndEnd(c, fmt.Sprintf("Failed to create Volcengine request: %s", err.Error()))
	}

	s.sendEvent(c, TestEvent{Type: "test_start", Model: requestedModel})

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	resp, err := s.httpUpstream.DoWithTLS(upstreamReq, proxyURL, account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
	if err != nil {
		return s.sendErrorAndEnd(c, fmt.Sprintf("Volcengine request failed: %s", err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		errMsg := fmt.Sprintf("Volcengine API returned %d: %s", resp.StatusCode, string(body))
		if resp.StatusCode == http.StatusForbidden {
			_ = s.accountRepo.SetError(ctx, account.ID, errMsg)
		}
		return s.sendErrorAndEnd(c, errMsg)
	}

	return s.processOpenAIChatCompletionsStream(c, resp.Body)
}

func volcengineAccountSupportsRequestedModel(account *Account, requestedModel string) bool {
	requested := strings.TrimSpace(requestedModel)
	if requested == "" {
		return true
	}
	if len(account.GetModelMapping()) > 0 {
		return account.IsModelSupported(requested)
	}
	return IsVolcengineSupportedModel(requested)
}
