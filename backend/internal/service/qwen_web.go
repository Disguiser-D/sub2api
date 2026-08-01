package service

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/imroc/req/v3"
)

const (
	QwenWebDefaultBaseURL  = "https://chat.qwen.ai"
	QwenWebDefaultChatMode = "normal"
	QwenWebDefaultChatType = "t2t"
	QwenWebClientVersion   = "0.2.65"

	qwenWebClientCacheTTL        = 30 * time.Minute
	qwenWebClientCacheMaxEntries = 256
)

var (
	errQwenWebUnsupportedInput  = errors.New("qwen web only supports text chat messages")
	errQwenWebNoAssistantAnswer = errors.New("qwen web fallback chat fetch returned no assistant answer")
	qwenWebClientCache          sync.Map
	qwenWebPollIntervals        = []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second, 40 * time.Second, 60 * time.Second}
)

type qwenWebCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain,omitempty"`
	Path   string `json:"path,omitempty"`
}

type qwenWebClient struct {
	client *req.Client
}

type qwenWebClientCacheEntry struct {
	client    *qwenWebClient
	expiresAt time.Time
}

type qwenWebCompletionRequest struct {
	OriginalModel string
	UpstreamModel string
	Prompt        string
	Stream        bool
	IncludeUsage  bool
}

type qwenWebCompletionResult struct {
	Answer       string
	Thinking     string
	RequestID    string
	ResponseID   string
	FinishReason string
	Complete     bool
	FirstTokenMs *int
}

type qwenWebStreamChunk struct {
	Content         string
	ThinkingContent string
	Done            bool
	FinishReason    string
}

type qwenWebSSEEvent struct {
	Content          string
	ThinkingContent  string
	ThinkingSnapshot bool
	Finished         bool
	Stopped          bool
	Error            string
	ChatID           string
	ParentID         string
	ResponseID       string
	FinishReason     string
	SawAnswer        bool
	SawThinking      bool
}

type qwenWebChatAnswer struct {
	Answer       string
	Thinking     string
	Done         bool
	FinishReason string
	IsStop       bool
	MessageID    string
}

type qwenWebError struct {
	StatusCode int
	Body       []byte
	Header     http.Header
	Message    string
}

type qwenWebIncompleteError struct {
	ChatID       string
	ResponseID   string
	Answer       string
	FinishReason string
	Reason       string
}

func (e *qwenWebError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("qwen web upstream error: %d", e.StatusCode)
}

func (e *qwenWebIncompleteError) Error() string {
	if e == nil {
		return ""
	}
	reason := strings.TrimSpace(e.Reason)
	if reason == "" {
		reason = "stream ended before assistant message was marked done"
	}
	return "qwen web completion incomplete: " + reason
}

func newQwenWebClientForAccount(account *Account) (*qwenWebClient, error) {
	if account == nil {
		return nil, errors.New("account is nil")
	}
	baseURL := account.GetQwenWebBaseURL()
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	cookies, sig, err := qwenWebCookiesFromAccount(account)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%d|%s|%s|%s", account.ID, baseURL, strings.TrimSpace(proxyURL), sig)
	now := time.Now()
	if cached, ok := qwenWebClientCache.Load(key); ok {
		if entry, ok := cached.(*qwenWebClientCacheEntry); ok && entry != nil && entry.client != nil && now.Before(entry.expiresAt) {
			return entry.client, nil
		}
		qwenWebClientCache.Delete(key)
	}
	pruneQwenWebClientCache(now)

	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse qwen base_url: %w", err)
	}
	httpCookies := make([]*http.Cookie, 0, len(cookies))
	for _, c := range cookies {
		name := strings.TrimSpace(c.Name)
		value := c.Value
		if name == "" || value == "" {
			continue
		}
		path := strings.TrimSpace(c.Path)
		if path == "" {
			path = "/"
		}
		httpCookies = append(httpCookies, &http.Cookie{
			Name:   name,
			Value:  value,
			Domain: strings.TrimSpace(c.Domain),
			Path:   path,
		})
	}
	if len(httpCookies) == 0 {
		return nil, errors.New("qwen web cookies are empty")
	}
	jar.SetCookies(u, httpCookies)

	client := req.C().
		ImpersonateChrome().
		SetCookieJar(jar)
	if trimmedProxy, _, err := proxyurl.Parse(proxyURL); err != nil {
		return nil, err
	} else if trimmedProxy != "" {
		client.SetProxyURL(trimmedProxy)
	}

	wrapped := &qwenWebClient{client: client}
	entry := &qwenWebClientCacheEntry{client: wrapped, expiresAt: now.Add(qwenWebClientCacheTTL)}
	actual, loaded := qwenWebClientCache.LoadOrStore(key, entry)
	if loaded {
		if cachedEntry, ok := actual.(*qwenWebClientCacheEntry); ok && cachedEntry != nil && cachedEntry.client != nil && now.Before(cachedEntry.expiresAt) {
			return cachedEntry.client, nil
		}
		qwenWebClientCache.Store(key, entry)
	}
	pruneQwenWebClientCache(now)
	return wrapped, nil
}

func newQwenWebModelListClientForAccount(account *Account) (*qwenWebClient, error) {
	if account == nil {
		return nil, errors.New("account is nil")
	}
	if _, _, err := qwenWebCookiesFromAccount(account); err == nil {
		return newQwenWebClientForAccount(account)
	}

	client := req.C().ImpersonateChrome()
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	if trimmedProxy, _, err := proxyurl.Parse(proxyURL); err != nil {
		return nil, err
	} else if trimmedProxy != "" {
		client.SetProxyURL(trimmedProxy)
	}
	return &qwenWebClient{client: client}, nil
}

func pruneQwenWebClientCache(now time.Time) {
	count := 0
	qwenWebClientCache.Range(func(key, value any) bool {
		entry, ok := value.(*qwenWebClientCacheEntry)
		if !ok || entry == nil || entry.client == nil || !now.Before(entry.expiresAt) {
			qwenWebClientCache.Delete(key)
			return true
		}
		count++
		if count > qwenWebClientCacheMaxEntries {
			qwenWebClientCache.Delete(key)
		}
		return true
	})
}

func ValidateSupportedAlibabaAccount(platform, accountType string, credentials map[string]any, extra map[string]any) error {
	trimmedPlatform := strings.TrimSpace(platform)
	if !strings.EqualFold(trimmedPlatform, PlatformAlibaba) {
		return nil
	}
	if platform != PlatformAlibaba {
		return errors.New("alibaba account platform must be exactly alibaba")
	}
	if strings.TrimSpace(accountType) != AccountTypeCookie {
		return errors.New("alibaba currently only supports qwen web cookie accounts")
	}
	if accountType != AccountTypeCookie {
		return errors.New("alibaba qwen web account type must be exactly cookie")
	}
	account := &Account{
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: credentials,
		Extra:       extra,
	}
	if strings.TrimSpace(account.GetExtraString("alibaba_account_type")) != "qwen_web" {
		return errors.New("alibaba account requires extra.alibaba_account_type=qwen_web")
	}
	if _, _, err := qwenWebCookiesFromAccount(account); err != nil {
		return err
	}
	return nil
}

func qwenWebCookiesFromAccount(account *Account) ([]qwenWebCookie, string, error) {
	if account == nil || account.Credentials == nil {
		return nil, "", errors.New("qwen web cookies are required")
	}
	raw, ok := account.Credentials["cookies"]
	if !ok || raw == nil {
		if cookieHeader := strings.TrimSpace(account.GetCredential("cookie")); cookieHeader != "" {
			cookies := parseQwenRawCookieHeader(cookieHeader, account.GetQwenWebBaseURL())
			if len(cookies) == 0 {
				return nil, "", errors.New("qwen web cookies are empty")
			}
			return cookies, qwenCookieSignature(cookies), nil
		}
		return nil, "", errors.New("qwen web cookies are required")
	}

	b, err := json.Marshal(raw)
	if err != nil {
		return nil, "", fmt.Errorf("marshal qwen cookies: %w", err)
	}
	var cookies []qwenWebCookie
	if err := json.Unmarshal(b, &cookies); err != nil {
		return nil, "", fmt.Errorf("parse qwen cookies: %w", err)
	}
	filtered := cookies[:0]
	for _, c := range cookies {
		if strings.TrimSpace(c.Name) == "" || c.Value == "" {
			continue
		}
		if strings.TrimSpace(c.Path) == "" {
			c.Path = "/"
		}
		filtered = append(filtered, c)
	}
	if len(filtered) == 0 {
		return nil, "", errors.New("qwen web cookies are empty")
	}
	return filtered, qwenCookieSignature(filtered), nil
}

func parseQwenRawCookieHeader(header string, baseURL string) []qwenWebCookie {
	u, _ := url.Parse(baseURL)
	domain := ""
	if u != nil {
		domain = u.Hostname()
	}
	if domain == "" {
		domain = "chat.qwen.ai"
	}
	parts := strings.Split(header, ";")
	cookies := make([]qwenWebCookie, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		idx := strings.Index(part, "=")
		if idx <= 0 {
			continue
		}
		name := strings.TrimSpace(part[:idx])
		value := strings.TrimSpace(part[idx+1:])
		if name == "" || value == "" {
			continue
		}
		cookies = append(cookies, qwenWebCookie{Name: name, Value: value, Domain: domain, Path: "/"})
	}
	return cookies
}

func qwenCookieSignature(cookies []qwenWebCookie) string {
	h := sha256.New()
	for _, c := range cookies {
		_, _ = h.Write([]byte(c.Name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(c.Value))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(c.Domain))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(c.Path))
		_, _ = h.Write([]byte{0xff})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (c *qwenWebClient) FetchModels(ctx context.Context, baseURL string) ([]byte, int, error) {
	if c == nil || c.client == nil {
		return nil, 0, errors.New("qwen web client is nil")
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	resp, err := c.client.R().
		SetContext(ctx).
		SetHeaders(qwenWebAuthHeaders(base)).
		Get(buildQwenWebModelsURL(base))
	if err != nil {
		return nil, 0, err
	}
	body, err := resp.ToBytes()
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func (c *qwenWebClient) ValidateAuth(ctx context.Context, account *Account) error {
	base := account.GetQwenWebBaseURL()
	resp, err := c.client.R().
		SetContext(ctx).
		SetHeaders(qwenWebAuthHeaders(base)).
		Get(base + "/api/v1/auths")
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	body, _ := resp.ToBytes()
	return &qwenWebError{StatusCode: resp.StatusCode, Body: body, Header: resp.Header.Clone(), Message: "qwen web auth failed: " + responseSnippet(body)}
}

func (c *qwenWebClient) CreateChat(ctx context.Context, account *Account, model string) (string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", errors.New("qwen web model is required")
	}
	base := account.GetQwenWebBaseURL()
	payload := buildQwenWebNewChatPayload(model, account.GetQwenWebChatMode(), account.GetQwenWebChatType())
	resp, err := c.client.R().
		SetContext(ctx).
		SetHeaders(qwenWebNewChatHeaders(base)).
		SetBodyJsonMarshal(payload).
		Post(base + "/api/v2/chats/new")
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := resp.ToBytes()
		return "", &qwenWebError{StatusCode: resp.StatusCode, Body: body, Header: resp.Header.Clone(), Message: "qwen web chat creation failed: " + responseSnippet(body)}
	}
	var decoded struct {
		Data struct {
			ID any `json:"id"`
		} `json:"data"`
	}
	if err := resp.UnmarshalJson(&decoded); err != nil {
		return "", err
	}
	chatID := strings.TrimSpace(fmt.Sprint(decoded.Data.ID))
	if chatID == "" || chatID == "<nil>" {
		return "", errors.New("qwen web chat creation response missing chat id")
	}
	return chatID, nil
}

func (c *qwenWebClient) StreamCompletion(
	ctx context.Context,
	account *Account,
	chatID string,
	prompt string,
	model string,
	onChunk func(qwenWebStreamChunk) error,
) (*qwenWebCompletionResult, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, errors.New("qwen web model is required")
	}
	base := account.GetQwenWebBaseURL()
	payload := buildQwenWebCompletionPayload(chatID, prompt, model, account.GetQwenWebChatMode(), account.GetQwenWebChatType())
	headers := qwenWebCompletionHeaders(base, chatID)
	streamClient := c.streamCompletionClient()
	if streamClient == nil {
		return nil, errors.New("qwen web client is nil")
	}
	resp, err := streamClient.R().
		SetContext(ctx).
		DisableAutoReadResponse().
		SetHeaders(headers).
		SetBodyJsonMarshal(payload).
		Post(base + "/api/v2/chat/completions?chat_id=" + url.QueryEscape(chatID))
	if err != nil {
		return nil, err
	}
	defer func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, &qwenWebError{StatusCode: resp.StatusCode, Body: body, Header: resp.Header.Clone(), Message: "qwen web completion failed: " + responseSnippet(body)}
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/json") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, &qwenWebError{StatusCode: http.StatusBadGateway, Body: body, Header: resp.Header.Clone(), Message: "qwen web completion failed: " + qwenWebJSONErrorMessage(body)}
	}

	result := &qwenWebCompletionResult{RequestID: resp.Header.Get("x-request-id")}
	var answer strings.Builder
	var thinking strings.Builder
	thinkingSnapshot := ""
	streamFinished := false
	sawDoneSentinel := false
	streamFinishReason := ""
	responseID := ""
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), defaultMaxLineSize)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			sawDoneSentinel = true
			break
		}
		event := parseQwenWebSSEData([]byte(data))
		if event.Error != "" {
			result.Answer = answer.String()
			result.ResponseID = responseID
			return result, &qwenWebError{StatusCode: http.StatusBadGateway, Body: []byte(data), Header: resp.Header.Clone(), Message: "qwen web stream error: " + event.Error}
		}
		if event.ResponseID != "" {
			responseID = event.ResponseID
		}
		if event.ChatID != "" {
			chatID = event.ChatID
		}
		if event.FinishReason != "" {
			streamFinishReason = event.FinishReason
		}
		thinkingContent := qwenWebThinkingDelta(event, &thinkingSnapshot)
		if thinkingContent != "" {
			thinking.WriteString(thinkingContent)
			if result.FirstTokenMs == nil {
				ms := 0
				result.FirstTokenMs = &ms
			}
			if onChunk != nil {
				if err := onChunk(qwenWebStreamChunk{ThinkingContent: thinkingContent}); err != nil {
					result.Answer = answer.String()
					result.Thinking = thinking.String()
					result.ResponseID = responseID
					return result, err
				}
			}
		}
		if event.Content != "" {
			answer.WriteString(event.Content)
			if result.FirstTokenMs == nil {
				ms := 0
				result.FirstTokenMs = &ms
			}
			if onChunk != nil {
				if err := onChunk(qwenWebStreamChunk{Content: event.Content}); err != nil {
					result.Answer = answer.String()
					result.Thinking = thinking.String()
					result.ResponseID = responseID
					return result, err
				}
			}
		}
		if event.Finished {
			streamFinished = true
			break
		}
	}
	result.Answer = answer.String()
	result.Thinking = thinking.String()
	result.ResponseID = responseID
	streamErr := scanner.Err()
	if streamErr != nil || !streamFinished || result.Answer == "" {
		recovered, err := c.PollChatAnswerUntilDone(ctx, account, chatID, responseID, nil)
		if err != nil {
			reason := err.Error()
			if streamErr != nil {
				reason = streamErr.Error()
			} else if sawDoneSentinel && !streamFinished {
				reason = "stream ended with [DONE] before answer phase finished"
			}
			return result, &qwenWebIncompleteError{
				ChatID:       chatID,
				ResponseID:   responseID,
				Answer:       result.Answer,
				FinishReason: streamFinishReason,
				Reason:       reason,
			}
		}
		result.ResponseID = recovered.MessageID
		result.FinishReason = qwenWebFinishReasonToOpenAI(recovered.FinishReason)
		recoveredThinking := recovered.Thinking
		currentThinking := result.Thinking
		switch {
		case recoveredThinking == "":
		case currentThinking == "":
			result.Thinking = recoveredThinking
			if onChunk != nil {
				if err := onChunk(qwenWebStreamChunk{ThinkingContent: recoveredThinking}); err != nil {
					return result, err
				}
			}
		case strings.HasPrefix(recoveredThinking, currentThinking):
			suffix := strings.TrimPrefix(recoveredThinking, currentThinking)
			result.Thinking = recoveredThinking
			if onChunk != nil && suffix != "" {
				if err := onChunk(qwenWebStreamChunk{ThinkingContent: suffix}); err != nil {
					return result, err
				}
			}
		case onChunk == nil:
			result.Thinking = recoveredThinking
		}
		current := result.Answer
		switch {
		case current == "":
			result.Answer = recovered.Answer
			if onChunk != nil && recovered.Answer != "" {
				if err := onChunk(qwenWebStreamChunk{Content: recovered.Answer}); err != nil {
					return result, err
				}
			}
		case strings.HasPrefix(recovered.Answer, current):
			suffix := strings.TrimPrefix(recovered.Answer, current)
			result.Answer = recovered.Answer
			if onChunk != nil && suffix != "" {
				if err := onChunk(qwenWebStreamChunk{Content: suffix}); err != nil {
					return result, err
				}
			}
		case onChunk == nil:
			result.Answer = recovered.Answer
		default:
			return result, &qwenWebIncompleteError{
				ChatID:       chatID,
				ResponseID:   responseID,
				Answer:       result.Answer,
				FinishReason: recovered.FinishReason,
				Reason:       "recovered answer does not extend streamed prefix",
			}
		}
		result.Complete = true
	} else {
		result.Complete = true
		result.FinishReason = qwenWebFinishReasonToOpenAI(streamFinishReason)
	}
	if result.FinishReason == "" {
		result.FinishReason = "stop"
	}
	if onChunk != nil {
		if err := onChunk(qwenWebStreamChunk{Done: true, FinishReason: result.FinishReason}); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (c *qwenWebClient) streamCompletionClient() *req.Client {
	if c == nil || c.client == nil {
		return nil
	}
	// req/v3 defaults http.Client.Timeout to 2 minutes, which cancels long SSE
	// reads while Qwen Web is still generating. Keep the shared transport so
	// this does not create a separate connection pool per completion request.
	streamClient := c.client.Clone()
	streamClient.Transport = c.client.Transport
	streamClient.GetClient().Transport = c.client.GetClient().Transport
	return streamClient.SetTimeout(0)
}

func qwenWebThinkingDelta(event qwenWebSSEEvent, previousSnapshot *string) string {
	if event.ThinkingContent == "" {
		return ""
	}
	if !event.ThinkingSnapshot || previousSnapshot == nil {
		return event.ThinkingContent
	}
	previous := *previousSnapshot
	current := event.ThinkingContent
	*previousSnapshot = current
	switch {
	case previous == "":
		return current
	case current == previous:
		return ""
	case strings.HasPrefix(current, previous):
		return strings.TrimPrefix(current, previous)
	default:
		return current
	}
}

func (c *qwenWebClient) FetchChatAnswer(ctx context.Context, account *Account, chatID string, headers map[string]string) (string, error) {
	answer, err := c.FetchChatAnswerState(ctx, account, chatID, "", headers)
	if err != nil {
		return "", err
	}
	if answer.Answer != "" {
		return answer.Answer, nil
	}
	return "", errQwenWebNoAssistantAnswer
}

func (c *qwenWebClient) FetchChatAnswerState(ctx context.Context, account *Account, chatID string, responseID string, headers map[string]string) (qwenWebChatAnswer, error) {
	base := account.GetQwenWebBaseURL()
	if headers == nil {
		headers = qwenWebChatHeaders(base, chatID)
	}
	resp, err := c.client.R().
		SetContext(ctx).
		SetHeaders(headers).
		Get(base + "/api/v2/chats/" + url.PathEscape(chatID))
	if err != nil {
		return qwenWebChatAnswer{}, err
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := resp.ToBytes()
		return qwenWebChatAnswer{}, &qwenWebError{StatusCode: resp.StatusCode, Body: body, Header: resp.Header.Clone(), Message: "qwen web chat fetch failed: " + responseSnippet(body)}
	}
	var decoded map[string]any
	if err := resp.UnmarshalJson(&decoded); err != nil {
		return qwenWebChatAnswer{}, err
	}
	if answer := extractQwenChatAnswerFromChatData(decoded["data"], responseID); answer.MessageID != "" || answer.Answer != "" || answer.Done {
		return answer, nil
	}
	return qwenWebChatAnswer{}, errQwenWebNoAssistantAnswer
}

func (c *qwenWebClient) PollChatAnswerUntilDone(ctx context.Context, account *Account, chatID string, responseID string, headers map[string]string) (qwenWebChatAnswer, error) {
	var last qwenWebChatAnswer
	for attempt := 0; ; attempt++ {
		answer, err := c.FetchChatAnswerState(ctx, account, chatID, responseID, headers)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return last, ctxErr
			}
			if errors.Is(err, errQwenWebNoAssistantAnswer) {
				if err := sleepWithContext(ctx, qwenWebPollInterval(attempt)); err != nil {
					return last, err
				}
				continue
			}
			return last, err
		}
		last = answer
		if answer.Done {
			if answer.Answer != "" {
				return answer, nil
			}
			return answer, errors.New("qwen web chat fetch returned done assistant message with empty answer")
		}
		if err := sleepWithContext(ctx, qwenWebPollInterval(attempt)); err != nil {
			return last, err
		}
	}
}

func qwenWebPollInterval(attempt int) time.Duration {
	if len(qwenWebPollIntervals) == 0 {
		return 0
	}
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(qwenWebPollIntervals) {
		return qwenWebPollIntervals[len(qwenWebPollIntervals)-1]
	}
	return qwenWebPollIntervals[attempt]
}

func qwenWebAuthHeaders(baseURL string) map[string]string {
	origin := strings.TrimRight(baseURL, "/")
	return qwenWebHeaders(origin, map[string]string{
		"Accept":  "application/json",
		"Origin":  origin,
		"Referer": origin + "/",
	})
}

func qwenWebNewChatHeaders(baseURL string) map[string]string {
	origin := strings.TrimRight(baseURL, "/")
	return qwenWebHeaders(origin, map[string]string{
		"Accept":       "application/json, text/plain, */*",
		"Content-Type": "application/json",
		"Origin":       origin,
		"Referer":      origin + "/c/new-chat",
		"X-Request-Id": uuid.NewString(),
	})
}

func qwenWebCompletionHeaders(baseURL, chatID string) map[string]string {
	origin := strings.TrimRight(baseURL, "/")
	return qwenWebHeaders(origin, map[string]string{
		"Accept":            "application/json",
		"Content-Type":      "application/json",
		"Origin":            origin,
		"Referer":           origin + "/c/" + chatID,
		"X-Accel-Buffering": "no",
		"X-Request-Id":      uuid.NewString(),
	})
}

func qwenWebChatHeaders(baseURL, chatID string) map[string]string {
	origin := strings.TrimRight(baseURL, "/")
	return qwenWebHeaders(origin, map[string]string{
		"Accept":       "application/json, text/plain, */*",
		"Origin":       origin,
		"Referer":      origin + "/c/" + chatID,
		"X-Request-Id": uuid.NewString(),
	})
}

func qwenWebHeaders(origin string, headers map[string]string) map[string]string {
	if headers == nil {
		headers = map[string]string{}
	}
	if strings.TrimSpace(headers["Accept"]) == "" {
		headers["Accept"] = "application/json"
	}
	if strings.TrimSpace(headers["Origin"]) == "" {
		headers["Origin"] = origin
	}
	if strings.TrimSpace(headers["Referer"]) == "" {
		headers["Referer"] = origin + "/"
	}
	headers["Version"] = QwenWebClientVersion
	headers["source"] = "web"
	headers["Timezone"] = qwenWebTimezoneHeader(time.Now())
	return headers
}

func qwenWebTimezoneHeader(t time.Time) string {
	return t.Local().Format("Mon Jan 02 2006 15:04:05 GMT-0700")
}

func buildQwenWebNewChatPayload(model string, chatMode string, chatType string) map[string]any {
	model = strings.TrimSpace(model)
	if strings.TrimSpace(chatMode) == "" {
		chatMode = QwenWebDefaultChatMode
	}
	if strings.TrimSpace(chatType) == "" {
		chatType = QwenWebDefaultChatType
	}
	return map[string]any{
		"title":      "API Chat",
		"models":     []string{model},
		"chat_mode":  chatMode,
		"chat_type":  chatType,
		"timestamp":  time.Now().UnixMilli(),
		"project_id": "",
	}
}

func buildQwenWebCompletionPayload(chatID, prompt, model, chatMode, chatType string) map[string]any {
	model = strings.TrimSpace(model)
	if strings.TrimSpace(chatMode) == "" {
		chatMode = QwenWebDefaultChatMode
	}
	if strings.TrimSpace(chatType) == "" {
		chatType = QwenWebDefaultChatType
	}
	now := time.Now().Unix()
	return map[string]any{
		"stream":             true,
		"version":            "2.1",
		"incremental_output": true,
		"chat_id":            chatID,
		"chat_mode":          chatMode,
		"model":              model,
		"parent_id":          nil,
		"messages": []map[string]any{
			{
				"fid":         uuid.NewString(),
				"parentId":    nil,
				"childrenIds": []string{},
				"role":        "user",
				"content":     prompt,
				"user_action": "chat",
				"files":       []any{},
				"timestamp":   now,
				"models":      []string{model},
				"chat_type":   chatType,
				"feature_config": map[string]any{
					"thinking_enabled": true,
					"output_schema":    "phase",
					"research_mode":    "normal",
					"auto_thinking":    true,
					"thinking_mode":    "Auto",
					"thinking_format":  "summary",
					"auto_search":      true,
				},
				"extra":         map[string]any{"meta": map[string]any{"subChatType": chatType}},
				"sub_chat_type": chatType,
				"parent_id":     nil,
			},
		},
		"timestamp": now,
	}
}

func parseQwenWebSSEData(data []byte) qwenWebSSEEvent {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return qwenWebSSEEvent{}
	}
	var parsed qwenWebSSEEvent
	if created, ok := raw["response.created"].(map[string]any); ok {
		parsed.ChatID = cleanQwenString(created["chat_id"])
		parsed.ParentID = cleanQwenString(created["parent_id"])
		parsed.ResponseID = cleanQwenString(firstNonEmptyAny(created["response_id"], created["message_id"], created["id"]))
	}
	if stopped, ok := raw["response.stopped"].(map[string]any); ok {
		parsed.Stopped = true
		parsed.Finished = true
		parsed.ChatID = cleanQwenString(firstNonEmptyAny(stopped["chat_id"], raw["chat_id"]))
		parsed.ResponseID = cleanQwenString(firstNonEmptyAny(stopped["response_id"], stopped["message_id"], stopped["id"]))
		parsed.FinishReason = cleanQwenString(firstNonEmptyAny(stopped["finished_reason"], stopped["finish_reason"], stopped["reason"]))
	}
	if errMessage := qwenWebEventErrorMessage(raw["error"]); errMessage != "" {
		parsed.Error = errMessage
		return parsed
	}
	if reason := cleanQwenString(firstNonEmptyAny(raw["finished_reason"], raw["finish_reason"])); reason != "" {
		parsed.FinishReason = reason
	}
	choices, ok := raw["choices"].([]any)
	if !ok {
		return parsed
	}
	var answerBuilder strings.Builder
	var thinkingBuilder strings.Builder
	for _, choiceRaw := range choices {
		choice, ok := choiceRaw.(map[string]any)
		if !ok {
			continue
		}
		if reason := cleanQwenString(firstNonEmptyAny(choice["finished_reason"], choice["finish_reason"])); reason != "" {
			parsed.FinishReason = reason
		}
		delta, ok := choice["delta"].(map[string]any)
		if !ok {
			continue
		}
		phase := cleanQwenString(delta["phase"])
		status := cleanQwenString(delta["status"])
		content := qwenContentString(delta["content"])
		if phase == "answer" {
			parsed.SawAnswer = true
			if content != "" {
				answerBuilder.WriteString(content)
			}
			if status == "finished" {
				parsed.Finished = true
			}
		} else if strings.Contains(strings.ToLower(phase), "thinking") {
			parsed.SawThinking = true
			if summary := qwenThinkingSummaryFromMap(delta); summary != "" {
				thinkingBuilder.WriteString(summary)
				parsed.ThinkingSnapshot = true
			} else if content != "" {
				thinkingBuilder.WriteString(content)
			}
		}
		if reason := cleanQwenString(firstNonEmptyAny(delta["finished_reason"], delta["finish_reason"])); reason != "" {
			parsed.FinishReason = reason
		}
	}
	parsed.Content = answerBuilder.String()
	parsed.ThinkingContent = thinkingBuilder.String()
	return parsed
}

func qwenWebEventErrorMessage(raw any) string {
	switch v := raw.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		for _, key := range []string{"message", "msg", "detail", "code"} {
			if value := cleanQwenString(v[key]); value != "" {
				return value
			}
		}
		b, _ := json.Marshal(v)
		return strings.TrimSpace(string(b))
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func extractQwenAnswerFromChatData(raw any) string {
	return extractQwenChatAnswerFromChatData(raw, "").Answer
}

func extractQwenChatAnswerFromChatData(raw any, responseID string) qwenWebChatAnswer {
	data, ok := raw.(map[string]any)
	if !ok {
		return qwenWebChatAnswer{}
	}
	historyMessages := qwenHistoryMessages(data)
	responseID = cleanQwenString(responseID)
	if responseID != "" && len(historyMessages) > 0 {
		if rawMessage, ok := historyMessages[responseID]; ok {
			return extractQwenChatAnswerFromMessage(qwenMessageWithFallbackID(rawMessage, responseID))
		}
	}
	for _, id := range qwenCurrentResponseIDs(data) {
		if len(historyMessages) == 0 {
			break
		}
		if rawMessage, ok := historyMessages[id]; ok {
			return extractQwenChatAnswerFromMessage(qwenMessageWithFallbackID(rawMessage, id))
		}
	}
	messages := qwenChatAnswerCandidates(data)
	if len(messages) == 0 {
		return qwenWebChatAnswer{}
	}
	if responseID != "" {
		for _, rawMessage := range messages {
			answer := extractQwenChatAnswerFromMessage(rawMessage)
			if answer.MessageID == responseID {
				return answer
			}
		}
	}
	for _, id := range qwenCurrentResponseIDs(data) {
		for _, rawMessage := range messages {
			answer := extractQwenChatAnswerFromMessage(rawMessage)
			if answer.MessageID == id {
				return answer
			}
		}
	}
	for _, rawMessage := range messages {
		answer := extractQwenChatAnswerFromMessage(rawMessage)
		if answer.Answer != "" || answer.MessageID != "" || answer.Done {
			return answer
		}
	}
	return qwenWebChatAnswer{}
}

func qwenChatAnswerCandidates(data map[string]any) []any {
	var candidates []any
	if messages, ok := data["messages"].([]any); ok {
		for i := len(messages) - 1; i >= 0; i-- {
			if qwenMessageRole(messages[i]) == "assistant" {
				candidates = append(candidates, messages[i])
			}
		}
	}
	if messages := qwenHistoryMessages(data); len(messages) > 0 {
		for _, messageID := range sortedQwenHistoryMessageIDs(messages) {
			if qwenMessageRole(messages[messageID]) == "assistant" {
				candidates = append(candidates, qwenMessageWithFallbackID(messages[messageID], messageID))
			}
		}
	}
	if messages := qwenHistoryMessageList(data); len(messages) > 0 {
		sort.SliceStable(messages, func(i, j int) bool {
			return qwenMessageTimestampFromMessage(messages[i]) > qwenMessageTimestampFromMessage(messages[j])
		})
		for _, message := range messages {
			if qwenMessageRole(message) == "assistant" {
				candidates = append(candidates, message)
			}
		}
	}
	return candidates
}

func qwenMessageWithFallbackID(raw any, id string) any {
	id = cleanQwenString(id)
	if id == "" {
		return raw
	}
	msg, ok := raw.(map[string]any)
	if !ok || cleanQwenString(msg["id"]) != "" {
		return raw
	}
	copied := make(map[string]any, len(msg)+1)
	for key, value := range msg {
		copied[key] = value
	}
	copied["id"] = id
	return copied
}

func qwenCurrentResponseIDs(data map[string]any) []string {
	var ids []string
	appendID := func(raw any) {
		id := cleanQwenString(raw)
		if id != "" {
			ids = append(ids, id)
		}
	}
	if values, ok := data["currentResponseIds"].([]any); ok {
		for i := len(values) - 1; i >= 0; i-- {
			appendID(values[i])
		}
	}
	appendID(data["currentId"])
	if chat, ok := data["chat"].(map[string]any); ok {
		if history, ok := chat["history"].(map[string]any); ok {
			if values, ok := history["currentResponseIds"].([]any); ok {
				for i := len(values) - 1; i >= 0; i-- {
					appendID(values[i])
				}
			}
			appendID(history["currentId"])
		}
	}
	return ids
}

func qwenHistoryMessages(data map[string]any) map[string]any {
	chat, ok := data["chat"].(map[string]any)
	if !ok {
		return nil
	}
	history, ok := chat["history"].(map[string]any)
	if !ok {
		return nil
	}
	messages, ok := history["messages"].(map[string]any)
	if !ok {
		return nil
	}
	return messages
}

func qwenHistoryMessageList(data map[string]any) []any {
	chat, ok := data["chat"].(map[string]any)
	if !ok {
		return nil
	}
	history, ok := chat["history"].(map[string]any)
	if !ok {
		return nil
	}
	messages, ok := history["messages"].([]any)
	if !ok {
		return nil
	}
	return messages
}

func sortedQwenHistoryMessageIDs(messages map[string]any) []string {
	type candidate struct {
		id        string
		timestamp int64
	}
	candidates := make([]candidate, 0, len(messages))
	for id, raw := range messages {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		candidates = append(candidates, candidate{id: id, timestamp: qwenMessageTimestamp(msg["timestamp"])})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].timestamp == candidates[j].timestamp {
			return candidates[i].id > candidates[j].id
		}
		return candidates[i].timestamp > candidates[j].timestamp
	})
	ids := make([]string, 0, len(candidates))
	for _, item := range candidates {
		ids = append(ids, item.id)
	}
	return ids
}

func qwenMessageTimestamp(raw any) int64 {
	switch v := raw.(type) {
	case json.Number:
		i, _ := v.Int64()
		return i
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case string:
		i, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return i
	default:
		return 0
	}
}

func qwenMessageTimestampFromMessage(raw any) int64 {
	msg, ok := raw.(map[string]any)
	if !ok {
		return 0
	}
	return qwenMessageTimestamp(msg["timestamp"])
}

func qwenMessageRole(raw any) string {
	msg, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	return cleanQwenString(msg["role"])
}

func extractQwenAnswerFromMessage(raw any) string {
	return extractQwenChatAnswerFromMessage(raw).Answer
}

func extractQwenChatAnswerFromMessage(raw any) qwenWebChatAnswer {
	msg, ok := raw.(map[string]any)
	if !ok || strings.TrimSpace(fmt.Sprint(msg["role"])) != "assistant" {
		return qwenWebChatAnswer{}
	}
	answer := qwenWebChatAnswer{
		Done:         qwenBool(msg["done"]),
		FinishReason: cleanQwenString(firstNonEmptyAny(msg["finished_reason"], msg["finish_reason"])),
		IsStop:       qwenBool(msg["is_stop"]),
		MessageID:    cleanQwenString(firstNonEmptyAny(msg["id"], msg["message_id"], msg["response_id"])),
	}
	if list, ok := msg["content_list"].([]any); ok {
		var answerBuilder strings.Builder
		var thinkingBuilder strings.Builder
		for _, itemRaw := range list {
			item, ok := itemRaw.(map[string]any)
			if !ok {
				continue
			}
			content := qwenContentString(item["content"])
			phase := strings.TrimSpace(fmt.Sprint(item["phase"]))
			switch {
			case phase == "answer":
				if content != "" {
					answerBuilder.WriteString(content)
				}
			case strings.Contains(strings.ToLower(phase), "thinking"):
				if summary := qwenThinkingSummaryFromMap(item); summary != "" {
					thinkingBuilder.WriteString(summary)
				} else if content != "" {
					thinkingBuilder.WriteString(content)
				}
			}
		}
		if thinkingBuilder.Len() > 0 {
			answer.Thinking = thinkingBuilder.String()
		}
		if answerBuilder.Len() > 0 {
			answer.Answer = answerBuilder.String()
		}
		if answer.Answer != "" || answer.Thinking != "" {
			return answer
		}
	}
	if content, ok := msg["content"].(string); ok {
		answer.Answer = content
	}
	return answer
}

func qwenContentString(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func qwenThinkingSummaryFromMap(raw map[string]any) string {
	extra, ok := raw["extra"].(map[string]any)
	if !ok {
		return ""
	}
	parts := qwenSummaryContentStrings(extra["summary_thought"])
	if len(parts) == 0 {
		parts = qwenSummaryContentStrings(extra["summary_title"])
	}
	return strings.Join(parts, "\n")
}

func qwenSummaryContentStrings(raw any) []string {
	block, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	content := block["content"]
	switch v := content.(type) {
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			text := cleanQwenString(item)
			if text != "" {
				parts = append(parts, text)
			}
		}
		return parts
	case []string:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			text := strings.TrimSpace(item)
			if text != "" {
				parts = append(parts, text)
			}
		}
		return parts
	case string:
		if text := strings.TrimSpace(v); text != "" {
			return []string{text}
		}
	}
	return nil
}

func qwenBool(raw any) bool {
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(v))
		return b
	default:
		return false
	}
}

func cleanQwenString(raw any) string {
	value := strings.TrimSpace(fmt.Sprint(raw))
	if value == "" || value == "<nil>" {
		return ""
	}
	return value
}

func firstNonEmptyAny(values ...any) any {
	for _, value := range values {
		if cleanQwenString(value) != "" {
			return value
		}
	}
	return nil
}

func qwenWebFinishReasonToOpenAI(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "", "normal", "stop", "finished", "complete", "completed":
		return "stop"
	case "length", "max_tokens", "max_output_tokens", "token_limit", "max_length":
		return "length"
	case "content_filter", "safety", "sensitive":
		return "content_filter"
	default:
		return "length"
	}
}

func resolveQwenWebCompletionRequest(body []byte, account *Account) (*qwenWebCompletionRequest, error) {
	var req apicompat.ChatCompletionsRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("parse chat completions request: %w", err)
	}
	originalModel := strings.TrimSpace(req.Model)
	if originalModel == "" {
		return nil, errors.New("model is required for qwen web")
	}
	upstreamModel := originalModel
	if mapped, matched := account.ResolveMappedModel(originalModel); matched {
		upstreamModel = mapped
	}
	if strings.TrimSpace(upstreamModel) == "" {
		return nil, errors.New("mapped model is empty for qwen web")
	}
	prompt, err := qwenPromptFromChatMessages(req.Messages)
	if err != nil {
		return nil, err
	}
	return &qwenWebCompletionRequest{
		OriginalModel: originalModel,
		UpstreamModel: upstreamModel,
		Prompt:        prompt,
		Stream:        req.Stream,
		IncludeUsage:  req.StreamOptions != nil && req.StreamOptions.IncludeUsage,
	}, nil
}

func qwenPromptFromChatMessages(messages []apicompat.ChatMessage) (string, error) {
	if len(messages) == 0 {
		return "", errors.New("messages is required")
	}
	parts := make([]string, 0, len(messages))
	for _, msg := range messages {
		role := strings.TrimSpace(msg.Role)
		if role == "" {
			role = "user"
		}
		text, err := qwenTextFromChatContent(msg.Content)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		if role == "user" && len(parts) == 0 {
			parts = append(parts, text)
		} else {
			parts = append(parts, role+": "+text)
		}
	}
	prompt := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if prompt == "" {
		return "", errors.New("messages contain no text content")
	}
	return prompt, nil
}

func qwenTextFromChatContent(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, part := range parts {
			switch part.Type {
			case "text", "input_text":
				if part.Text != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(part.Text)
				}
			default:
				return "", errQwenWebUnsupportedInput
			}
		}
		return b.String(), nil
	}
	return "", errQwenWebUnsupportedInput
}

func (s *GatewayService) ForwardQwenWebFromChatCompletions(ctx context.Context, c *gin.Context, account *Account, body []byte) (*ForwardResult, error) {
	startTime := time.Now()
	req, err := resolveQwenWebCompletionRequest(body, account)
	if err != nil {
		writeGatewayCCError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	client, err := newQwenWebClientForAccount(account)
	if err != nil {
		writeGatewayCCError(c, http.StatusBadGateway, "upstream_error", err.Error())
		return nil, err
	}
	chatID, err := client.CreateChat(ctx, account, req.UpstreamModel)
	if err != nil {
		return nil, s.handleQwenWebForwardError(ctx, c, account, err, req.UpstreamModel)
	}
	if req.Stream {
		result, err := s.forwardQwenWebStreaming(ctx, c, account, client, chatID, req, startTime)
		if err != nil {
			if !c.Writer.Written() {
				return nil, s.handleQwenWebForwardError(ctx, c, account, err, req.UpstreamModel)
			}
			return nil, err
		}
		return result, nil
	}
	result, err := client.StreamCompletion(ctx, account, chatID, req.Prompt, req.UpstreamModel, nil)
	if err != nil {
		return nil, s.handleQwenWebForwardError(ctx, c, account, err, req.UpstreamModel)
	}
	writeQwenWebBufferedChatCompletion(c, req, result.Answer, result.Thinking, result.FinishReason)
	return &ForwardResult{
		RequestID:     result.RequestID,
		Usage:         estimateQwenUsage(req.Prompt, qwenCompletionUsageText(result.Answer, result.Thinking)),
		Model:         req.OriginalModel,
		UpstreamModel: req.UpstreamModel,
		Stream:        false,
		Duration:      time.Since(startTime),
	}, nil
}

func (s *GatewayService) forwardQwenWebStreaming(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	client *qwenWebClient,
	chatID string,
	req *qwenWebCompletionRequest,
	startTime time.Time,
) (*ForwardResult, error) {
	id := "chatcmpl_" + uuid.NewString()
	created := time.Now().Unix()
	firstChunk := true
	var answer strings.Builder
	var thinking strings.Builder
	var firstTokenMs *int
	onChunk := func(chunk qwenWebStreamChunk) error {
		if firstChunk {
			firstChunk = false
			setQwenWebStreamHeaders(c)
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
			if err := writeQwenWebChatChunk(c, id, created, req.OriginalModel, "assistant", ""); err != nil {
				return err
			}
		}
		if chunk.ThinkingContent != "" {
			thinking.WriteString(chunk.ThinkingContent)
			if err := writeQwenWebChatReasoningChunk(c, id, created, req.OriginalModel, chunk.ThinkingContent); err != nil {
				return err
			}
		}
		if chunk.Content != "" {
			answer.WriteString(chunk.Content)
			if err := writeQwenWebChatChunk(c, id, created, req.OriginalModel, "", chunk.Content); err != nil {
				return err
			}
		}
		if chunk.Done {
			if err := writeQwenWebChatStopChunk(c, id, created, req.OriginalModel, chunk.FinishReason); err != nil {
				return err
			}
			if req.IncludeUsage {
				if err := writeQwenWebChatUsageChunk(c, id, created, req.OriginalModel, estimateQwenUsage(req.Prompt, qwenCompletionUsageText(answer.String(), thinking.String()))); err != nil {
					return err
				}
			}
			_, err := fmt.Fprint(c.Writer, "data: [DONE]\n\n")
			if err == nil {
				c.Writer.Flush()
			}
			return err
		}
		c.Writer.Flush()
		return nil
	}
	result, err := client.StreamCompletion(ctx, account, chatID, req.Prompt, req.UpstreamModel, onChunk)
	if err != nil {
		return nil, err
	}
	return &ForwardResult{
		RequestID:     result.RequestID,
		Usage:         estimateQwenUsage(req.Prompt, qwenCompletionUsageText(result.Answer, result.Thinking)),
		Model:         req.OriginalModel,
		UpstreamModel: req.UpstreamModel,
		Stream:        true,
		Duration:      time.Since(startTime),
		FirstTokenMs:  firstTokenMs,
	}, nil
}

func setQwenWebStreamHeaders(c *gin.Context) {
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
}

func writeQwenWebBufferedChatCompletion(c *gin.Context, req *qwenWebCompletionRequest, answer string, thinking string, finishReason string) {
	usage := estimateQwenUsage(req.Prompt, qwenCompletionUsageText(answer, thinking))
	if strings.TrimSpace(finishReason) == "" {
		finishReason = "stop"
	}
	message := gin.H{
		"role":    "assistant",
		"content": answer,
	}
	if thinking != "" {
		message["reasoning_content"] = thinking
	}
	c.JSON(http.StatusOK, gin.H{
		"id":      "chatcmpl_" + uuid.NewString(),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   req.OriginalModel,
		"choices": []gin.H{
			{
				"index":         0,
				"message":       message,
				"finish_reason": finishReason,
			},
		},
		"usage": qwenUsageJSON(usage),
	})
}

func qwenCompletionUsageText(answer string, thinking string) string {
	if thinking == "" {
		return answer
	}
	if answer == "" {
		return thinking
	}
	return thinking + answer
}

func writeQwenWebChatChunk(c *gin.Context, id string, created int64, model string, role string, content string) error {
	delta := gin.H{}
	if role != "" {
		delta["role"] = role
	}
	if content != "" {
		delta["content"] = content
	}
	return writeQwenWebSSE(c, gin.H{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []gin.H{{"index": 0, "delta": delta, "finish_reason": nil}},
	})
}

func writeQwenWebChatReasoningChunk(c *gin.Context, id string, created int64, model string, thinking string) error {
	delta := gin.H{}
	if thinking != "" {
		delta["reasoning_content"] = thinking
	}
	return writeQwenWebSSE(c, gin.H{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []gin.H{{"index": 0, "delta": delta, "finish_reason": nil}},
	})
}

func writeQwenWebChatStopChunk(c *gin.Context, id string, created int64, model string, finishReason string) error {
	if strings.TrimSpace(finishReason) == "" {
		finishReason = "stop"
	}
	return writeQwenWebSSE(c, gin.H{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []gin.H{{"index": 0, "delta": gin.H{}, "finish_reason": finishReason}},
	})
}

func writeQwenWebChatUsageChunk(c *gin.Context, id string, created int64, model string, usage ClaudeUsage) error {
	return writeQwenWebSSE(c, gin.H{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []gin.H{},
		"usage":   qwenUsageJSON(usage),
	})
}

func writeQwenWebSSE(c *gin.Context, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.Writer, "data: %s\n\n", b)
	return err
}

func qwenUsageJSON(usage ClaudeUsage) gin.H {
	return gin.H{
		"prompt_tokens":     usage.InputTokens,
		"completion_tokens": usage.OutputTokens,
		"total_tokens":      usage.InputTokens + usage.OutputTokens,
	}
}

func estimateQwenUsage(prompt, answer string) ClaudeUsage {
	return ClaudeUsage{
		InputTokens:  estimateTextTokens(prompt),
		OutputTokens: estimateTextTokens(answer),
	}
}

func estimateTextTokens(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	runes := len([]rune(text))
	words := len(strings.Fields(text))
	estimate := runes / 4
	if words > estimate {
		estimate = words
	}
	if estimate < 1 {
		estimate = 1
	}
	return estimate
}

func (s *GatewayService) handleQwenWebForwardError(ctx context.Context, c *gin.Context, account *Account, err error, model string) error {
	var qerr *qwenWebError
	if errors.As(err, &qerr) {
		if s.rateLimitService != nil {
			s.rateLimitService.HandleUpstreamError(ctx, account, qerr.StatusCode, qerr.Header, qerr.Body, model)
		}
		setOpsUpstreamError(c, qerr.StatusCode, sanitizeUpstreamErrorMessage(qerr.Error()), "")
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: qerr.StatusCode,
			Kind:               "failover",
			Message:            sanitizeUpstreamErrorMessage(qerr.Error()),
		})
		if s.shouldFailoverUpstreamError(qerr.StatusCode) {
			return &UpstreamFailoverError{StatusCode: qerr.StatusCode, ResponseBody: qerr.Body, ResponseHeaders: qerr.Header}
		}
		writeGatewayCCError(c, mapUpstreamStatusCode(qerr.StatusCode), "upstream_error", sanitizeUpstreamErrorMessage(qerr.Error()))
		return err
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
	writeGatewayCCError(c, http.StatusBadGateway, "upstream_error", "Qwen Web request failed: "+safeErr)
	return err
}

func responseSnippet(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	s := string(body)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 400 {
		return s[:400]
	}
	return s
}

func qwenWebJSONErrorMessage(body []byte) string {
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err == nil {
		if ret, ok := decoded["ret"].([]any); ok && len(ret) > 0 {
			parts := make([]string, 0, len(ret))
			for _, item := range ret {
				if value := strings.TrimSpace(fmt.Sprint(item)); value != "" && value != "<nil>" {
					parts = append(parts, value)
				}
			}
			if len(parts) > 0 {
				message := strings.Join(parts, ": ")
				if data, ok := decoded["data"].(map[string]any); ok {
					if value := strings.TrimSpace(fmt.Sprint(data["url"])); value != "" && value != "<nil>" {
						message += ": " + value
					}
				}
				return message
			}
		}
		for _, key := range []string{"message", "error", "detail"} {
			if value := strings.TrimSpace(fmt.Sprint(decoded[key])); value != "" && value != "<nil>" {
				return value
			}
		}
	}
	return responseSnippet(body)
}

func (s *AccountTestService) testQwenWebAccountConnection(c *gin.Context, account *Account, modelID string, prompt string) error {
	ctx := c.Request.Context()
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.Flush()

	s.sendEvent(c, TestEvent{Type: "status", Status: "validating", Text: "Validating Qwen Web cookies..."})
	client, err := newQwenWebClientForAccount(account)
	if err != nil {
		s.sendEvent(c, TestEvent{Type: "error", Error: err.Error()})
		return err
	}
	if err := client.ValidateAuth(ctx, account); err != nil {
		s.sendEvent(c, TestEvent{Type: "error", Error: err.Error()})
		return err
	}

	model := strings.TrimSpace(modelID)
	if model == "" {
		err := errors.New("qwen web test model is required")
		s.sendEvent(c, TestEvent{Type: "error", Error: err.Error()})
		return err
	}
	if mapped, matched := account.ResolveMappedModel(model); matched {
		model = mapped
	}
	s.sendEvent(c, TestEvent{Type: "test_start", Model: model})
	testPrompt := strings.TrimSpace(prompt)
	if testPrompt == "" {
		testPrompt = "hi"
	}
	s.sendEvent(c, TestEvent{Type: "status", Status: "chat", Text: "Creating Qwen Web chat..."})
	chatID, err := client.CreateChat(ctx, account, model)
	if err != nil {
		s.sendEvent(c, TestEvent{Type: "error", Error: err.Error()})
		return err
	}
	s.sendEvent(c, TestEvent{Type: "status", Status: "streaming", Text: "Requesting Qwen Web completion...", Model: model})
	result, err := client.StreamCompletion(ctx, account, chatID, testPrompt, model, func(chunk qwenWebStreamChunk) error {
		if chunk.ThinkingContent != "" {
			s.sendEvent(c, TestEvent{Type: "reasoning", Text: chunk.ThinkingContent})
		}
		if chunk.Content != "" {
			s.sendEvent(c, TestEvent{Type: "content", Text: chunk.Content})
		}
		return nil
	})
	if err != nil {
		s.sendEvent(c, TestEvent{Type: "error", Error: err.Error()})
		return err
	}
	s.sendEvent(c, TestEvent{Type: "test_complete", Success: true, Text: result.Answer, Model: model})
	return nil
}
