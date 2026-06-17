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
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/kilocode"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Volcengine (火山方舟) Agent/Coding Plan forwarding.
//
// The Coding Plan quota is only consumable by AI coding tools, so the upstream
// request must look exactly like one Kilo Code sends. Kilo Code talks to
// Volcengine over the OpenAI-compatible endpoint (/api/coding/v3/chat/completions)
// via the Vercel AI SDK. We therefore always egress as OpenAI Chat Completions
// with the Kilo fingerprint (see internal/pkg/kilocode), regardless of whether
// the client spoke Anthropic (/v1/messages) or OpenAI (/v1/chat/completions) to us.
//
// Inbound conversion reuses the apicompat converters (Anthropic↔Responses↔CC).
// The upstream is always streamed (Kilo always streams); non-streaming clients
// get the stream accumulated into a single response.

const (
	volcengineClientCC        = "cc"        // client spoke OpenAI Chat Completions
	volcengineClientAnthropic = "anthropic" // client spoke Anthropic Messages
)

// volcengineChatBody is the egress Chat Completions body. Field order matches
// @ai-sdk/openai-compatible's getArgs output so the serialized JSON looks like a
// real Kilo Code request: model, max_tokens, temperature, top_p, reasoning_effort,
// messages, tools, tool_choice, then stream + stream_options.
type volcengineChatBody struct {
	Model           string                       `json:"model"`
	MaxTokens       *int                         `json:"max_tokens,omitempty"`
	Temperature     *float64                     `json:"temperature,omitempty"`
	TopP            *float64                     `json:"top_p,omitempty"`
	ReasoningEffort string                       `json:"reasoning_effort,omitempty"`
	Messages        []apicompat.ChatMessage      `json:"messages"`
	Tools           []apicompat.ChatTool         `json:"tools,omitempty"`
	ToolChoice      json.RawMessage              `json:"tool_choice,omitempty"`
	Stream          bool                         `json:"stream"`
	StreamOptions   *apicompat.ChatStreamOptions `json:"stream_options,omitempty"`
}

// buildVolcengineKiloBody shapes a Chat Completions request into the body Kilo
// Code would send: forced model, always streamed with stream_options.include_usage.
//
// max_tokens follows the caller verbatim — any positive value is honored as-is
// (no cap) and the field is omitted entirely when unset. NOTE: real Kilo Code
// always sends max_tokens = min(model output limit, OUTPUT_TOKEN_MAX=32000), so
// omitting it or exceeding 32000 is an intentional, operator-accepted deviation
// from the Kilo fingerprint (kilocode.OutputTokenMax is no longer enforced here).
func buildVolcengineKiloBody(cc *apicompat.ChatCompletionsRequest, model string) ([]byte, error) {
	var maxTok *int
	switch {
	case cc.MaxTokens != nil && *cc.MaxTokens > 0:
		v := *cc.MaxTokens
		maxTok = &v
	case cc.MaxCompletionTokens != nil && *cc.MaxCompletionTokens > 0:
		v := *cc.MaxCompletionTokens
		maxTok = &v
	}

	body := volcengineChatBody{
		Model:           model,
		MaxTokens:       maxTok,
		Temperature:     cc.Temperature,
		TopP:            cc.TopP,
		ReasoningEffort: cc.ReasoningEffort,
		Messages:        cc.Messages,
		Tools:           cc.Tools,
		ToolChoice:      cc.ToolChoice,
		Stream:          true,
		StreamOptions:   &apicompat.ChatStreamOptions{IncludeUsage: true},
	}
	if body.Messages == nil {
		body.Messages = []apicompat.ChatMessage{}
	}
	return json.Marshal(&body)
}

// applyKiloVolcengineHeaders sets the impersonation headers in the casing a real
// Kilo Code request uses, via setHeaderRaw (bypassing Go canonicalization).
func applyKiloVolcengineHeaders(req *http.Request, account *Account, sessionID string) {
	profile := kilocode.ProfileFor(account.GetVolcengineKiloVariant())
	ua := profile.UserAgent
	if override := account.GetVolcengineUserAgent(); override != "" {
		ua = override
	}

	setHeaderRaw(req.Header, "Content-Type", "application/json")
	setHeaderRaw(req.Header, "Authorization", "Bearer "+account.GetVolcengineAPIKey())
	setHeaderRaw(req.Header, "User-Agent", ua)
	setHeaderRaw(req.Header, "HTTP-Referer", profile.Referer)
	setHeaderRaw(req.Header, "X-Title", profile.Title)
	if sessionID != "" {
		setHeaderRaw(req.Header, "x-session-affinity", sessionID)
	}
}

// buildVolcengineUpstreamRequest builds the POST to /chat/completions with the
// Kilo body + headers. It is package-level so admin account tests can exercise
// the same egress construction as the runtime gateway.
func buildVolcengineUpstreamRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	cc *apicompat.ChatCompletionsRequest,
	model string,
) (*http.Request, []byte, error) {
	body, err := buildVolcengineKiloBody(cc, model)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal volcengine body: %w", err)
	}

	url := account.GetVolcengineBaseURL() + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("new volcengine request: %w", err)
	}
	applyKiloVolcengineHeaders(req, account, getSessionID(c))
	return req, body, nil
}

func (s *GatewayService) buildVolcengineUpstreamRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	cc *apicompat.ChatCompletionsRequest,
	model string,
) (*http.Request, []byte, error) {
	return buildVolcengineUpstreamRequest(ctx, c, account, cc, model)
}

// ForwardVolcengineFromChatCompletions handles an inbound OpenAI Chat Completions
// request against a Volcengine group (near-passthrough egress).
func (s *GatewayService) ForwardVolcengineFromChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*ForwardResult, error) {
	startTime := time.Now()

	var cc apicompat.ChatCompletionsRequest
	if err := json.Unmarshal(body, &cc); err != nil {
		return nil, fmt.Errorf("parse chat completions request: %w", err)
	}
	clientIncludeUsage := cc.StreamOptions != nil && cc.StreamOptions.IncludeUsage
	return s.forwardVolcengine(ctx, c, account, &cc, volcengineClientCC, cc.Stream, clientIncludeUsage, cc.Model, startTime)
}

// ForwardVolcengineFromAnthropic handles an inbound Anthropic Messages request
// against a Volcengine group: Anthropic → Responses → Chat Completions egress,
// with the response converted back to Anthropic.
func (s *GatewayService) ForwardVolcengineFromAnthropic(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*ForwardResult, error) {
	startTime := time.Now()

	var anthReq apicompat.AnthropicRequest
	if err := json.Unmarshal(body, &anthReq); err != nil {
		return nil, fmt.Errorf("parse anthropic request: %w", err)
	}
	responsesReq, err := apicompat.AnthropicToResponses(&anthReq)
	if err != nil {
		return nil, fmt.Errorf("convert anthropic to responses: %w", err)
	}
	cc, err := apicompat.ResponsesToChatCompletionsRequest(responsesReq)
	if err != nil {
		return nil, fmt.Errorf("convert responses to chat completions: %w", err)
	}
	return s.forwardVolcengine(ctx, c, account, cc, volcengineClientAnthropic, anthReq.Stream, false, anthReq.Model, startTime)
}

// resolveVolcengineUpstreamModel 选择发往火山方舟（Ark）的上游模型。
//
// 调度阶段（isModelSupportedByAccount 的 Volcengine 分支）已保证 requestedModel
// 受该账号支持：要么命中账号 model_mapping（白名单 identity / 显式映射 / 通配符），
// 要么是 curated 的已知 Ark 模型。因此这里只做「映射或透传」，不再为外来模型名
// 兜底成默认模型——不受支持的模型在调度阶段就已失败，不会走到这里。
//
// 仅当 requestedModel 为空（少数客户端不带 model）时才回退到账号默认模型。
func resolveVolcengineUpstreamModel(account *Account, requestedModel string) string {
	requested := strings.TrimSpace(requestedModel)
	if requested == "" {
		return account.GetVolcengineModel()
	}
	// 命中账号级映射（白名单 identity、显式映射或通配符）→ 使用映射结果。
	if mapped, matched := account.ResolveMappedModel(requested); matched {
		return mapped
	}
	// 未命中映射 = 空白名单下的已知 Ark 模型：原样透传。
	return requested
}

// forwardVolcengine performs the shared egress + response handling.
func (s *GatewayService) forwardVolcengine(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	cc *apicompat.ChatCompletionsRequest,
	clientFormat string,
	clientStream bool,
	clientIncludeUsage bool,
	originalModel string,
	startTime time.Time,
) (*ForwardResult, error) {
	upstreamModel := resolveVolcengineUpstreamModel(account, originalModel)

	upstreamCtx, releaseUpstreamCtx := detachStreamUpstreamContext(ctx, true)
	upstreamReq, _, err := s.buildVolcengineUpstreamRequest(upstreamCtx, c, account, cc, upstreamModel)
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build volcengine request: %w", err)
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	resp, err := s.httpUpstream.DoWithTLS(upstreamReq, proxyURL, account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		safeErr := sanitizeUpstreamErrorMessage(err.Error())
		setOpsUpstreamError(c, 0, safeErr, "")
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: 0,
			Kind:               "request_error",
			Message:            safeErr,
		})
		s.writeVolcengineError(c, clientFormat, http.StatusBadGateway, "server_error", "Upstream request failed")
		return nil, fmt.Errorf("volcengine upstream request failed: %s", safeErr)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		respBody, _ := s.readUpstreamErrorBody(resp)
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))

		upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))

		if s.shouldFailoverUpstreamError(resp.StatusCode) {
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "failover",
				Message:            upstreamMsg,
			})
			if s.rateLimitService != nil {
				s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, upstreamModel)
			}
			return nil, &UpstreamFailoverError{
				StatusCode:   resp.StatusCode,
				ResponseBody: respBody,
			}
		}

		s.writeVolcengineError(c, clientFormat, mapUpstreamStatusCode(resp.StatusCode), "server_error", upstreamMsg)
		return nil, fmt.Errorf("volcengine upstream error: %d %s", resp.StatusCode, upstreamMsg)
	}

	if clientFormat == volcengineClientAnthropic {
		if clientStream {
			return s.handleVolcengineStreamToAnthropic(resp, c, originalModel, upstreamModel, startTime)
		}
		return s.handleVolcengineBufferedToAnthropic(resp, c, originalModel, upstreamModel, startTime)
	}
	if clientStream {
		return s.handleVolcengineStreamToCC(resp, c, originalModel, upstreamModel, startTime, clientIncludeUsage)
	}
	return s.handleVolcengineBufferedToCC(resp, c, originalModel, upstreamModel, startTime)
}

// writeVolcengineError writes an error response in the client's protocol format.
func (s *GatewayService) writeVolcengineError(c *gin.Context, clientFormat string, statusCode int, errType, message string) {
	if clientFormat == volcengineClientAnthropic {
		MarkResponseCommitted(c)
		c.JSON(statusCode, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    errType,
				"message": message,
			},
		})
		return
	}
	writeGatewayCCError(c, statusCode, errType, message)
}

func (s *GatewayService) newVolcengineScanner(body io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	return scanner
}

// handleVolcengineStreamToCC pipes the upstream Chat Completions SSE back to the
// client, rewriting the model to the client's requested name. A trailing
// usage-only chunk is dropped when the client did not request stream usage.
func (s *GatewayService) handleVolcengineStreamToCC(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	upstreamModel string,
	startTime time.Time,
	clientIncludeUsage bool,
) (*ForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	var usage ClaudeUsage
	var firstTokenMs *int
	firstChunk := true
	clientDisconnected := false

	scanner := s.newVolcengineScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[len("data:"):])
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}

		var chunk apicompat.ChatCompletionsChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}

		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}
		if chunk.Usage != nil {
			mergeChatUsageIntoClaude(&usage, chunk.Usage)
		}
		// Drop the trailing usage-only chunk when the client did not opt in.
		if len(chunk.Choices) == 0 && chunk.Usage != nil && !clientIncludeUsage {
			continue
		}

		chunk.Model = originalModel
		sse, err := apicompat.ChatChunkToSSE(chunk)
		if err != nil {
			continue
		}
		if _, err := fmt.Fprint(c.Writer, sse); err != nil {
			clientDisconnected = true
			break
		}
		c.Writer.Flush()
	}

	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		logger.L().Warn("volcengine cc stream: read error", zap.Error(err), zap.String("request_id", requestID))
	}

	if !clientDisconnected {
		_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
		c.Writer.Flush()
	}

	return &ForwardResult{
		RequestID:        requestID,
		Usage:            usage,
		Model:            originalModel,
		UpstreamModel:    upstreamModel,
		Stream:           true,
		Duration:         time.Since(startTime),
		FirstTokenMs:     firstTokenMs,
		ClientDisconnect: clientDisconnected,
	}, nil
}

// handleVolcengineBufferedToCC accumulates the forced-stream upstream into a
// single Chat Completions JSON response.
func (s *GatewayService) handleVolcengineBufferedToCC(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	upstreamModel string,
	startTime time.Time,
) (*ForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	ccResp, usage, err := s.accumulateVolcengineCCStream(resp)
	if err != nil && ccResp == nil {
		writeGatewayCCError(c, http.StatusBadGateway, "server_error", "Upstream stream ended without a response")
		return nil, fmt.Errorf("volcengine buffered: %w", err)
	}
	ccResp.Model = originalModel

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	if respBytes, mErr := json.Marshal(ccResp); mErr == nil {
		c.Data(http.StatusOK, "application/json; charset=utf-8", respBytes)
	} else {
		c.JSON(http.StatusOK, ccResp)
	}

	return &ForwardResult{
		RequestID:     requestID,
		Usage:         usage,
		Model:         originalModel,
		UpstreamModel: upstreamModel,
		Stream:        false,
		Duration:      time.Since(startTime),
	}, nil
}

// handleVolcengineStreamToAnthropic converts the upstream Chat Completions SSE
// into Anthropic SSE via the Responses intermediate.
func (s *GatewayService) handleVolcengineStreamToAnthropic(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	upstreamModel string,
	startTime time.Time,
) (*ForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	ccState := apicompat.NewChatCompletionsToResponsesStreamState(originalModel)
	anthState := apicompat.NewResponsesEventToAnthropicState()

	var usage ClaudeUsage
	var firstTokenMs *int
	firstChunk := true
	clientDisconnected := false

	emitAnthropic := func(events []apicompat.AnthropicStreamEvent) bool {
		for i := range events {
			sse, err := apicompat.ResponsesAnthropicEventToSSE(events[i])
			if err != nil {
				continue
			}
			if _, werr := fmt.Fprint(c.Writer, sse); werr != nil {
				return true
			}
		}
		if len(events) > 0 {
			c.Writer.Flush()
		}
		return false
	}

	emitResponses := func(events []apicompat.ResponsesStreamEvent) bool {
		for i := range events {
			anthEvents := apicompat.ResponsesEventToAnthropicEvents(&events[i], anthState)
			if emitAnthropic(anthEvents) {
				return true
			}
		}
		return false
	}

	scanner := s.newVolcengineScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[len("data:"):])
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}

		var chunk apicompat.ChatCompletionsChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}
		if chunk.Usage != nil {
			mergeChatUsageIntoClaude(&usage, chunk.Usage)
		}

		resEvents := apicompat.ChatCompletionsChunkToResponsesEvents(&chunk, ccState)
		if emitResponses(resEvents) {
			clientDisconnected = true
			break
		}
	}

	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		logger.L().Warn("volcengine anthropic stream: read error", zap.Error(err), zap.String("request_id", requestID))
	}

	if !clientDisconnected {
		finalRes := apicompat.FinalizeChatCompletionsResponsesStream(ccState)
		if !emitResponses(finalRes) {
			finalAnth := apicompat.FinalizeResponsesAnthropicStream(anthState)
			emitAnthropic(finalAnth)
		}
	}

	return &ForwardResult{
		RequestID:        requestID,
		Usage:            usage,
		Model:            originalModel,
		UpstreamModel:    upstreamModel,
		Stream:           true,
		Duration:         time.Since(startTime),
		FirstTokenMs:     firstTokenMs,
		ClientDisconnect: clientDisconnected,
	}, nil
}

// handleVolcengineBufferedToAnthropic accumulates the upstream stream and
// converts Chat Completions → Responses → Anthropic for a non-streaming client.
func (s *GatewayService) handleVolcengineBufferedToAnthropic(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	upstreamModel string,
	startTime time.Time,
) (*ForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	ccResp, usage, err := s.accumulateVolcengineCCStream(resp)
	if err != nil && ccResp == nil {
		s.writeVolcengineError(c, volcengineClientAnthropic, http.StatusBadGateway, "api_error", "Upstream stream ended without a response")
		return nil, fmt.Errorf("volcengine buffered: %w", err)
	}

	responsesResp := apicompat.ChatCompletionsResponseToResponses(ccResp, originalModel)
	anthResp := apicompat.ResponsesToAnthropic(responsesResp, originalModel)

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	if respBytes, mErr := json.Marshal(anthResp); mErr == nil {
		c.Data(http.StatusOK, "application/json; charset=utf-8", respBytes)
	} else {
		c.JSON(http.StatusOK, anthResp)
	}

	return &ForwardResult{
		RequestID:     requestID,
		Usage:         usage,
		Model:         originalModel,
		UpstreamModel: upstreamModel,
		Stream:        false,
		Duration:      time.Since(startTime),
	}, nil
}

// accumulateVolcengineCCStream reads the upstream Chat Completions SSE and folds
// the deltas into a single ChatCompletionsResponse.
func (s *GatewayService) accumulateVolcengineCCStream(resp *http.Response) (*apicompat.ChatCompletionsResponse, ClaudeUsage, error) {
	var usage ClaudeUsage
	var chatUsage *apicompat.ChatUsage

	var contentBuilder strings.Builder
	var reasoningBuilder strings.Builder
	toolCalls := make(map[int]*apicompat.ChatToolCall)
	var toolOrder []int
	finishReason := ""
	id, model := "", ""
	var created int64
	sawData := false

	scanner := s.newVolcengineScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[len("data:"):])
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}

		var chunk apicompat.ChatCompletionsChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		sawData = true
		if id == "" && chunk.ID != "" {
			id = chunk.ID
		}
		if chunk.Created != 0 {
			created = chunk.Created
		}
		if chunk.Model != "" {
			model = chunk.Model
		}
		if chunk.Usage != nil {
			chatUsage = chunk.Usage
			mergeChatUsageIntoClaude(&usage, chunk.Usage)
		}

		for ci := range chunk.Choices {
			choice := &chunk.Choices[ci]
			if choice.Delta.Content != nil {
				contentBuilder.WriteString(*choice.Delta.Content)
			}
			if choice.Delta.ReasoningContent != nil {
				reasoningBuilder.WriteString(*choice.Delta.ReasoningContent)
			}
			for _, tc := range choice.Delta.ToolCalls {
				idx := 0
				if tc.Index != nil {
					idx = *tc.Index
				}
				existing, ok := toolCalls[idx]
				if !ok {
					nc := tc
					if nc.Type == "" {
						nc.Type = "function"
					}
					toolCalls[idx] = &nc
					toolOrder = append(toolOrder, idx)
					continue
				}
				if tc.ID != "" {
					existing.ID = tc.ID
				}
				if tc.Type != "" {
					existing.Type = tc.Type
				}
				if tc.Function.Name != "" {
					existing.Function.Name = tc.Function.Name
				}
				existing.Function.Arguments += tc.Function.Arguments
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				finishReason = *choice.FinishReason
			}
		}
	}

	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		logger.L().Warn("volcengine accumulate: read error", zap.Error(err))
	}

	if !sawData {
		return nil, usage, fmt.Errorf("no data received from upstream")
	}

	msg := apicompat.ChatMessage{Role: "assistant"}
	if contentBuilder.Len() > 0 {
		if b, err := json.Marshal(contentBuilder.String()); err == nil {
			msg.Content = b
		}
	}
	if reasoningBuilder.Len() > 0 {
		msg.ReasoningContent = reasoningBuilder.String()
	}
	for _, idx := range toolOrder {
		tc := toolCalls[idx]
		tc.Index = nil // non-streaming responses omit the index field
		msg.ToolCalls = append(msg.ToolCalls, *tc)
	}
	if finishReason == "" {
		if len(msg.ToolCalls) > 0 {
			finishReason = "tool_calls"
		} else {
			finishReason = "stop"
		}
	}

	out := &apicompat.ChatCompletionsResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: created,
		Model:   model,
		Choices: []apicompat.ChatChoice{{Index: 0, Message: msg, FinishReason: finishReason}},
		Usage:   chatUsage,
	}
	return out, usage, nil
}

// mergeChatUsageIntoClaude maps OpenAI Chat Completions usage onto ClaudeUsage.
// OpenAI prompt_tokens includes cached tokens, whereas Anthropic input_tokens
// excludes them, so cached tokens are subtracted out into CacheReadInputTokens.
func mergeChatUsageIntoClaude(dst *ClaudeUsage, u *apicompat.ChatUsage) {
	if dst == nil || u == nil {
		return
	}
	cached := 0
	if u.PromptTokensDetails != nil {
		cached = u.PromptTokensDetails.CachedTokens
	}
	input := u.PromptTokens - cached
	if input < 0 {
		input = u.PromptTokens
	}
	dst.InputTokens = input
	dst.OutputTokens = u.CompletionTokens
	dst.CacheReadInputTokens = cached
}
