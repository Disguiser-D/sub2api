package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func restoreQwenWebPollIntervals(t *testing.T, intervals ...time.Duration) {
	t.Helper()
	previous := qwenWebPollIntervals
	qwenWebPollIntervals = intervals
	t.Cleanup(func() {
		qwenWebPollIntervals = previous
	})
}

func TestQwenWebHeadersAndPayloadMirrorWebClient(t *testing.T) {
	base := "https://chat.qwen.ai"
	auth := qwenWebAuthHeaders(base)
	require.Equal(t, "application/json", auth["Accept"])
	require.Equal(t, base, auth["Origin"])
	require.Equal(t, base+"/", auth["Referer"])
	require.Empty(t, auth["Content-Type"])
	require.Equal(t, "0.2.65", QwenWebClientVersion)
	require.Equal(t, QwenWebClientVersion, auth["Version"])
	require.Equal(t, "web", auth["source"])
	require.NotEmpty(t, auth["Timezone"])

	newChatHeaders := qwenWebNewChatHeaders(base)
	require.Equal(t, "application/json, text/plain, */*", newChatHeaders["Accept"])
	require.Equal(t, "application/json", newChatHeaders["Content-Type"])
	require.Equal(t, base+"/c/new-chat", newChatHeaders["Referer"])
	require.NotEmpty(t, newChatHeaders["X-Request-Id"])
	require.Equal(t, QwenWebClientVersion, newChatHeaders["Version"])
	require.Equal(t, "web", newChatHeaders["source"])
	require.NotEmpty(t, newChatHeaders["Timezone"])

	completionHeaders := qwenWebCompletionHeaders(base, "chat_123")
	require.Equal(t, "application/json", completionHeaders["Accept"])
	require.Equal(t, "application/json", completionHeaders["Content-Type"])
	require.Equal(t, base+"/c/chat_123", completionHeaders["Referer"])
	require.Equal(t, "no", completionHeaders["X-Accel-Buffering"])
	require.NotEmpty(t, completionHeaders["X-Request-Id"])
	require.Equal(t, QwenWebClientVersion, completionHeaders["Version"])
	require.Equal(t, "web", completionHeaders["source"])
	require.NotEmpty(t, completionHeaders["Timezone"])

	chatHeaders := qwenWebChatHeaders(base, "chat_123")
	require.Equal(t, "application/json, text/plain, */*", chatHeaders["Accept"])
	require.Equal(t, base+"/c/chat_123", chatHeaders["Referer"])
	require.Empty(t, chatHeaders["Content-Type"])
	require.Equal(t, QwenWebClientVersion, chatHeaders["Version"])

	newChat := buildQwenWebNewChatPayload("qwen3.6-plus", "normal", "t2t")
	require.Equal(t, []string{"qwen3.6-plus"}, newChat["models"])
	require.Equal(t, "normal", newChat["chat_mode"])
	require.Equal(t, "t2t", newChat["chat_type"])
	require.Equal(t, "", newChat["project_id"])

	completion := buildQwenWebCompletionPayload("chat_123", "hi", "qwen3.6-plus", "normal", "t2t")
	require.Equal(t, true, completion["stream"])
	require.Equal(t, "2.1", completion["version"])
	require.Equal(t, true, completion["incremental_output"])
	require.Equal(t, "chat_123", completion["chat_id"])
	messages := completion["messages"].([]map[string]any)
	require.Len(t, messages, 1)
	require.Equal(t, "user", messages[0]["role"])
	require.Equal(t, "hi", messages[0]["content"])
	feature := messages[0]["feature_config"].(map[string]any)
	require.Equal(t, true, feature["thinking_enabled"])
	require.Equal(t, "phase", feature["output_schema"])
	require.Equal(t, true, feature["auto_search"])
}

func TestQwenWebTimezoneHeaderMatchesBrowserFormat(t *testing.T) {
	location := time.FixedZone("CST", 8*60*60)
	value := qwenWebTimezoneHeader(time.Date(2026, time.March, 31, 14, 6, 8, 0, location))
	require.Equal(t, "Tue Mar 31 2026 14:06:08 GMT+0800", value)
}

func TestParseQwenWebSSEDataOnlyAnswerPhase(t *testing.T) {
	event := parseQwenWebSSEData([]byte(`{"choices":[{"delta":{"phase":"thinking","content":"skip"}},{"delta":{"phase":"answer","content":"he"}}]}`))
	require.Equal(t, "he", event.Content)
	require.Equal(t, "skip", event.ThinkingContent)
	require.False(t, event.Finished)
	require.True(t, event.SawAnswer)
	require.True(t, event.SawThinking)

	event = parseQwenWebSSEData([]byte(`{"response.created":{"chat_id":"chat_123","response_id":"assistant_123","parent_id":"user_123"}}`))
	require.Equal(t, "chat_123", event.ChatID)
	require.Equal(t, "assistant_123", event.ResponseID)
	require.Equal(t, "user_123", event.ParentID)

	event = parseQwenWebSSEData([]byte(`{"choices":[{"delta":{"phase":"answer","content":"llo","status":"finished"}}]}`))
	require.Equal(t, "llo", event.Content)
	require.True(t, event.Finished)
}

func TestParseQwenWebSSEDataExtractsThinkingSummary(t *testing.T) {
	event := parseQwenWebSSEData([]byte(`{"choices":[{"delta":{"phase":"thinking_summary","content":"","extra":{"summary_thought":{"content":["first thought","second thought"]}}}}]}`))

	require.Empty(t, event.Content)
	require.Equal(t, "first thought\nsecond thought", event.ThinkingContent)
	require.True(t, event.ThinkingSnapshot)
	require.True(t, event.SawThinking)
}

func TestQwenPromptFromChatMessagesRejectsNonText(t *testing.T) {
	body := []byte(`{
		"model":"qwen3.6-plus",
		"messages":[
			{"role":"system","content":"You are concise."},
			{"role":"user","content":[{"type":"text","text":"hello"}]}
		]
	}`)
	req, err := resolveQwenWebCompletionRequest(body, &Account{
		Platform: PlatformAlibaba,
		Type:     AccountTypeCookie,
		Extra:    map[string]any{"alibaba_account_type": "qwen_web"},
	})
	require.NoError(t, err)
	require.Contains(t, req.Prompt, "system: You are concise.")
	require.Contains(t, req.Prompt, "user: hello")

	badContent, _ := json.Marshal([]map[string]any{{"type": "image_url", "image_url": map[string]any{"url": "x"}}})
	badBody, _ := json.Marshal(map[string]any{
		"model":    "qwen3.6-plus",
		"messages": []map[string]any{{"role": "user", "content": json.RawMessage(badContent)}},
	})
	_, err = resolveQwenWebCompletionRequest(badBody, &Account{
		Platform: PlatformAlibaba,
		Type:     AccountTypeCookie,
		Extra:    map[string]any{"alibaba_account_type": "qwen_web"},
	})
	require.ErrorIs(t, err, errQwenWebUnsupportedInput)
}

func TestExtractQwenAnswerFromChatData(t *testing.T) {
	data := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{
				"role": "assistant",
				"content_list": []any{
					map[string]any{"phase": "thinking", "content": "skip"},
					map[string]any{"phase": "answer", "content": "hello"},
					map[string]any{"phase": "answer", "content": " world"},
				},
			},
		},
	}
	require.Equal(t, "hello world", extractQwenAnswerFromChatData(data))
}

func TestExtractQwenAnswerFromChatDataUsesCurrentResponseID(t *testing.T) {
	data := map[string]any{
		"currentId":          "current_assistant",
		"currentResponseIds": []any{"older_assistant", "current_assistant"},
		"chat": map[string]any{
			"history": map[string]any{
				"messages": map[string]any{
					"current_assistant": map[string]any{
						"role": "assistant",
						"content_list": []any{
							map[string]any{"phase": "answer", "content": "current"},
						},
					},
					"older_assistant": map[string]any{
						"role": "assistant",
						"content_list": []any{
							map[string]any{"phase": "answer", "content": "older"},
						},
					},
				},
			},
		},
	}

	require.Equal(t, "current", extractQwenAnswerFromChatData(data))
}

func TestExtractQwenAnswerFromChatDataSortsHistoryFallbackByTimestamp(t *testing.T) {
	data := map[string]any{
		"chat": map[string]any{
			"history": map[string]any{
				"messages": map[string]any{
					"older_assistant": map[string]any{
						"role":      "assistant",
						"timestamp": float64(100),
						"content":   "older",
					},
					"newer_assistant": map[string]any{
						"role":      "assistant",
						"timestamp": float64(200),
						"content":   "newer",
					},
				},
			},
		},
	}

	require.Equal(t, "newer", extractQwenAnswerFromChatData(data))
}

func TestQwenWebStreamCompletionUsesLiveSSEBody(t *testing.T) {
	var seenRequest bool
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v2/chat/completions", r.URL.Path)
		require.Equal(t, "chat_123", r.URL.Query().Get("chat_id"))
		require.Equal(t, server.URL+"/c/chat_123", r.Header.Get("Referer"))
		require.Equal(t, "no", r.Header.Get("X-Accel-Buffering"))
		require.NotEmpty(t, r.Header.Get("X-Request-Id"))

		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, true, body["stream"])
		require.Equal(t, "2.1", body["version"])
		require.Equal(t, "chat_123", body["chat_id"])
		require.Equal(t, "qwen3.6-plus", body["model"])
		seenRequest = true

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"thinking\",\"content\":\"skip\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"answer\",\"content\":\"hello\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"answer\",\"content\":\" world\",\"status\":\"finished\"}}]}\n\n"))
	}))
	defer server.Close()

	client := &qwenWebClient{client: req.C()}
	account := &Account{
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: map[string]any{"base_url": server.URL, "cookies": []qwenWebCookie{{Name: "token", Value: "secret"}}},
		Extra:       map[string]any{"alibaba_account_type": "qwen_web"},
	}

	var chunks []string
	var thinkingChunks []string
	result, err := client.StreamCompletion(context.Background(), account, "chat_123", "hi", "qwen3.6-plus", func(chunk qwenWebStreamChunk) error {
		if chunk.ThinkingContent != "" {
			thinkingChunks = append(thinkingChunks, chunk.ThinkingContent)
		}
		if chunk.Content != "" {
			chunks = append(chunks, chunk.Content)
		}
		return nil
	})
	require.NoError(t, err)
	require.True(t, seenRequest)
	require.Equal(t, "hello world", result.Answer)
	require.Equal(t, "skip", result.Thinking)
	require.Equal(t, []string{"skip"}, thinkingChunks)
	require.Equal(t, []string{"hello", " world"}, chunks)
}

func TestQwenWebStreamCompletionClientDisablesTotalTimeout(t *testing.T) {
	client := &qwenWebClient{client: req.C()}

	streamClient := client.streamCompletionClient()

	require.NotNil(t, streamClient)
	require.Equal(t, 2*time.Minute, client.client.GetClient().Timeout)
	require.Zero(t, streamClient.GetClient().Timeout)
	require.Same(t, client.client.Transport, streamClient.Transport)
	require.Same(t, client.client.GetClient().Transport, streamClient.GetClient().Transport)
}

func TestQwenWebAccountTestSendsStreamingHeadersAndStartEvent(t *testing.T) {
	qwenWebClientCache.Clear()
	t.Cleanup(qwenWebClientCache.Clear)

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auths":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"user_123"}}`))
		case "/api/v2/chats/new":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"chat_123"}}`))
		case "/api/v2/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"answer\",\"content\":\"hello\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"answer\",\"content\":\" world\",\"status\":\"finished\"}}]}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
	account := &Account{
		ID:          987654,
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: map[string]any{"base_url": server.URL, "cookies": []qwenWebCookie{{Name: "token", Value: "secret"}}},
		Extra:       map[string]any{"alibaba_account_type": "qwen_web"},
	}

	err := (&AccountTestService{}).testQwenWebAccountConnection(c, account, "qwen3.6-plus", "say hello")
	require.NoError(t, err)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, "no", rec.Header().Get("X-Accel-Buffering"))

	body := rec.Body.String()
	require.Contains(t, body, `"type":"status","text":"Validating Qwen Web cookies..."`)
	require.Contains(t, body, `"type":"test_start","model":"qwen3.6-plus"`)
	require.Contains(t, body, `"type":"content","text":"hello"`)
	require.Contains(t, body, `"type":"content","text":" world"`)
	require.Contains(t, body, `"type":"test_complete","text":"hello world","model":"qwen3.6-plus","success":true`)
	require.Less(t, strings.Index(body, `"type":"test_start"`), strings.Index(body, `"type":"content","text":"hello"`))
}

func TestForwardQwenWebStreamingEmitsReasoningContent(t *testing.T) {
	qwenWebClientCache.Clear()
	t.Cleanup(qwenWebClientCache.Clear)
	gin.SetMode(gin.TestMode)

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/chats/new":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"chat_123"}}`))
		case "/api/v2/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"response.created\":{\"chat_id\":\"chat_123\",\"response_id\":\"assistant_123\"}}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"thinking_summary\",\"content\":\"\",\"extra\":{\"summary_thought\":{\"content\":[\"think first\"]}}}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"thinking_summary\",\"content\":\"\",\"extra\":{\"summary_thought\":{\"content\":[\"think first\",\"think second\"]}}}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"thinking_summary\",\"content\":\"\",\"extra\":{\"summary_thought\":{\"content\":[\"think first\",\"think second\"]}}}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"answer\",\"content\":\"final answer\",\"status\":\"finished\"}}]}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	account := &Account{
		ID:       1001,
		Name:     "qwen",
		Platform: PlatformAlibaba,
		Type:     AccountTypeCookie,
		Credentials: map[string]any{
			"base_url": server.URL,
			"cookies":  []qwenWebCookie{{Name: "token", Value: "secret"}},
		},
		Extra: map[string]any{"alibaba_account_type": "qwen_web"},
	}
	body := []byte(`{"model":"qwen3.6-plus","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)

	result, err := (&GatewayService{}).ForwardQwenWebFromChatCompletions(context.Background(), c, account, body)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Stream)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Contains(t, rec.Body.String(), `"reasoning_content":"think first"`)
	require.Contains(t, rec.Body.String(), `think second`)
	require.Contains(t, rec.Body.String(), `"content":"final answer"`)
	require.Contains(t, rec.Body.String(), `data: [DONE]`)
}

func TestForwardQwenWebNonStreamingIncludesReasoningContent(t *testing.T) {
	qwenWebClientCache.Clear()
	t.Cleanup(qwenWebClientCache.Clear)
	gin.SetMode(gin.TestMode)

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/chats/new":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"chat_123"}}`))
		case "/api/v2/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"thinking_summary\",\"content\":\"\",\"extra\":{\"summary_thought\":{\"content\":[\"think first\"]}}}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"answer\",\"content\":\"final answer\",\"status\":\"finished\"}}]}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	account := &Account{
		ID:       1002,
		Name:     "qwen",
		Platform: PlatformAlibaba,
		Type:     AccountTypeCookie,
		Credentials: map[string]any{
			"base_url": server.URL,
			"cookies":  []qwenWebCookie{{Name: "token", Value: "secret"}},
		},
		Extra: map[string]any{"alibaba_account_type": "qwen_web"},
	}
	body := []byte(`{"model":"qwen3.6-plus","stream":false,"messages":[{"role":"user","content":"hi"}]}`)

	result, err := (&GatewayService{}).ForwardQwenWebFromChatCompletions(context.Background(), c, account, body)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.Stream)
	require.Equal(t, "think first", gjson.Get(rec.Body.String(), "choices.0.message.reasoning_content").String())
	require.Equal(t, "final answer", gjson.Get(rec.Body.String(), "choices.0.message.content").String())
}

func TestQwenWebStreamCompletionRecoversPartialAnswerFromHistory(t *testing.T) {
	restoreQwenWebPollIntervals(t, time.Millisecond)

	var seenFetch bool
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/chat/completions":
			require.Equal(t, "chat_123", r.URL.Query().Get("chat_id"))
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"response.created\":{\"chat_id\":\"chat_123\",\"response_id\":\"assistant_123\"}}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"answer\",\"content\":\"hello\"}}]}\n\n"))
		case "/api/v2/chats/chat_123":
			seenFetch = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"chat":{"history":{"messages":{"assistant_123":{"role":"assistant","done":true,"finished_reason":"normal","content_list":[{"phase":"answer","content":"hello world"}]}},"currentResponseIds":["assistant_123"],"currentId":"assistant_123"}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := &qwenWebClient{client: req.C()}
	account := &Account{
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: map[string]any{"base_url": server.URL, "cookies": []qwenWebCookie{{Name: "token", Value: "secret"}}},
		Extra:       map[string]any{"alibaba_account_type": "qwen_web"},
	}

	var chunks []string
	var finishReason string
	result, err := client.StreamCompletion(context.Background(), account, "chat_123", "hi", "qwen3.6-plus", func(chunk qwenWebStreamChunk) error {
		if chunk.Content != "" {
			chunks = append(chunks, chunk.Content)
		}
		if chunk.Done {
			finishReason = chunk.FinishReason
		}
		return nil
	})
	require.NoError(t, err)
	require.True(t, seenFetch)
	require.True(t, result.Complete)
	require.Equal(t, "hello world", result.Answer)
	require.Equal(t, "stop", result.FinishReason)
	require.Equal(t, "stop", finishReason)
	require.Equal(t, []string{"hello", " world"}, chunks)
}

func TestQwenWebStreamCompletionDoesNotAcceptFinishedReasonWithoutDone(t *testing.T) {
	restoreQwenWebPollIntervals(t, time.Millisecond)

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"response.created\":{\"chat_id\":\"chat_123\",\"response_id\":\"assistant_123\"}}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"phase\":\"thinking\",\"content\":\"still thinking\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case "/api/v2/chats/chat_123":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"chat":{"history":{"messages":[{"id":"assistant_123","role":"assistant","done":false,"finished_reason":"normal","content":""}],"currentResponseIds":["assistant_123"],"currentId":"assistant_123"}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := &qwenWebClient{client: req.C()}
	account := &Account{
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: map[string]any{"base_url": server.URL, "cookies": []qwenWebCookie{{Name: "token", Value: "secret"}}},
		Extra:       map[string]any{"alibaba_account_type": "qwen_web"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()

	result, err := client.StreamCompletion(ctx, account, "chat_123", "hi", "qwen3.6-plus", nil)

	require.Error(t, err)
	var incomplete *qwenWebIncompleteError
	require.True(t, errors.As(err, &incomplete), "expected qwenWebIncompleteError, got %T: %v", err, err)
	require.NotNil(t, result)
	require.False(t, result.Complete)
	require.Empty(t, result.Answer)
	require.Equal(t, "still thinking", result.Thinking)
}

func TestQwenWebStreamCompletionPollsThroughMissingHistoryMessage(t *testing.T) {
	restoreQwenWebPollIntervals(t, time.Millisecond)

	fetches := 0
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"response.created\":{\"chat_id\":\"chat_123\",\"response_id\":\"assistant_123\"}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case "/api/v2/chats/chat_123":
			fetches++
			w.Header().Set("Content-Type", "application/json")
			if fetches == 1 {
				_, _ = w.Write([]byte(`{"data":{"chat":{"history":{"messages":[]}}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"chat":{"history":{"messages":[{"id":"assistant_123","role":"assistant","done":true,"finished_reason":"normal","content":"done answer"}],"currentResponseIds":["assistant_123"],"currentId":"assistant_123"}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := &qwenWebClient{client: req.C()}
	account := &Account{
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: map[string]any{"base_url": server.URL, "cookies": []qwenWebCookie{{Name: "token", Value: "secret"}}},
		Extra:       map[string]any{"alibaba_account_type": "qwen_web"},
	}

	result, err := client.StreamCompletion(context.Background(), account, "chat_123", "hi", "qwen3.6-plus", nil)

	require.NoError(t, err)
	require.GreaterOrEqual(t, fetches, 2)
	require.Equal(t, "done answer", result.Answer)
	require.True(t, result.Complete)
}

func TestFetchQwenChatAnswerStateHandlesShareHistoryMessageList(t *testing.T) {
	client := &qwenWebClient{client: req.C()}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v2/chats/chat_123", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"data": {
				"chat": {
					"history": {
						"messages": [
							{"id":"user_123","role":"user","content":"hi","done":true,"timestamp":100},
							{"id":"assistant_123","role":"assistant","done":true,"finished_reason":"normal","timestamp":101,"content_list":[{"phase":"thinking","content":"skip"},{"phase":"answer","content":"answer"}]}
						],
						"currentResponseIds":["assistant_123"],
						"currentId":"assistant_123"
					}
				}
			}
		}`))
	}))
	defer server.Close()

	account := &Account{
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: map[string]any{"base_url": server.URL, "cookies": []qwenWebCookie{{Name: "token", Value: "secret"}}},
		Extra:       map[string]any{"alibaba_account_type": "qwen_web"},
	}

	answer, err := client.FetchChatAnswerState(context.Background(), account, "chat_123", "assistant_123", nil)

	require.NoError(t, err)
	require.Equal(t, "answer", answer.Answer)
	require.Equal(t, "skip", answer.Thinking)
	require.True(t, answer.Done)
	require.Equal(t, "normal", answer.FinishReason)
	require.Equal(t, "assistant_123", answer.MessageID)
}

func TestQwenWebStreamCompletionSurfacesJSONUpstreamError(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v2/chat/completions", r.URL.Path)
		require.Equal(t, QwenWebClientVersion, r.Header.Get("Version"))
		require.Equal(t, "web", r.Header.Get("source"))
		require.NotEmpty(t, r.Header.Get("Timezone"))

		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ret":["FAIL_SYS_USER_VALIDATE","RGV587_ERROR::SM::captcha required"],"data":{"url":"https://example.invalid/punish"}}`))
	}))
	defer server.Close()

	client := &qwenWebClient{client: req.C()}
	account := &Account{
		Platform:    PlatformAlibaba,
		Type:        AccountTypeCookie,
		Credentials: map[string]any{"base_url": server.URL, "cookies": []qwenWebCookie{{Name: "token", Value: "secret"}}},
		Extra:       map[string]any{"alibaba_account_type": "qwen_web"},
	}

	result, err := client.StreamCompletion(context.Background(), account, "chat_123", "hi", "qwen3.6-plus", nil)

	require.Nil(t, result)
	var qerr *qwenWebError
	require.True(t, errors.As(err, &qerr), "expected qwenWebError, got %T: %v", err, err)
	require.Equal(t, http.StatusBadGateway, qerr.StatusCode)
	require.Contains(t, qerr.Error(), "FAIL_SYS_USER_VALIDATE")
	require.Contains(t, qerr.Error(), "captcha required")
	require.Contains(t, qerr.Error(), "https://example.invalid/punish")
}

func TestResolveQwenWebCompletionRequestRequiresModel(t *testing.T) {
	_, err := resolveQwenWebCompletionRequest([]byte(`{"messages":[{"role":"user","content":"hi"}]}`), &Account{
		Platform: PlatformAlibaba,
		Type:     AccountTypeCookie,
		Extra:    map[string]any{"alibaba_account_type": "qwen_web"},
	})
	require.ErrorContains(t, err, "model is required")
}

func TestValidateSupportedAlibabaAccount(t *testing.T) {
	validCredentials := map[string]any{"cookies": []map[string]any{{"name": "token", "value": "secret"}}}
	validExtra := map[string]any{"alibaba_account_type": "qwen_web"}

	require.NoError(t, ValidateSupportedAlibabaAccount(PlatformOpenAI, AccountTypeAPIKey, map[string]any{"api_key": "sk"}, nil))
	require.NoError(t, ValidateSupportedAlibabaAccount(PlatformAlibaba, AccountTypeCookie, validCredentials, validExtra))

	tests := []struct {
		name        string
		platform    string
		accountType string
		credentials map[string]any
		extra       map[string]any
		want        string
	}{
		{
			name:        "rejects api key alibaba",
			platform:    PlatformAlibaba,
			accountType: AccountTypeAPIKey,
			credentials: map[string]any{"api_key": "sk"},
			extra:       validExtra,
			want:        "only supports qwen web cookie accounts",
		},
		{
			name:        "rejects missing qwen marker",
			platform:    PlatformAlibaba,
			accountType: AccountTypeCookie,
			credentials: validCredentials,
			extra:       nil,
			want:        "extra.alibaba_account_type=qwen_web",
		},
		{
			name:        "rejects missing cookies",
			platform:    PlatformAlibaba,
			accountType: AccountTypeCookie,
			credentials: map[string]any{"base_url": "https://chat.qwen.ai"},
			extra:       validExtra,
			want:        "cookies are required",
		},
		{
			name:        "rejects invalid raw cookie",
			platform:    PlatformAlibaba,
			accountType: AccountTypeCookie,
			credentials: map[string]any{"cookie": "not-a-cookie"},
			extra:       validExtra,
			want:        "cookies are empty",
		},
		{
			name:        "rejects non canonical platform",
			platform:    " alibaba ",
			accountType: AccountTypeCookie,
			credentials: validCredentials,
			extra:       validExtra,
			want:        "platform must be exactly alibaba",
		},
		{
			name:        "rejects non canonical type",
			platform:    PlatformAlibaba,
			accountType: " cookie ",
			credentials: validCredentials,
			extra:       validExtra,
			want:        "type must be exactly cookie",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateSupportedAlibabaAccount(tt.platform, tt.accountType, tt.credentials, tt.extra)
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestQwenWebClientCachePrunesExpiredAndBoundsEntries(t *testing.T) {
	qwenWebClientCache.Clear()
	t.Cleanup(qwenWebClientCache.Clear)

	now := time.Now()
	qwenWebClientCache.Store("expired", &qwenWebClientCacheEntry{
		client:    &qwenWebClient{},
		expiresAt: now.Add(-time.Second),
	})
	for i := 0; i < qwenWebClientCacheMaxEntries+12; i++ {
		qwenWebClientCache.Store(fmt.Sprintf("live-%d", i), &qwenWebClientCacheEntry{
			client:    &qwenWebClient{},
			expiresAt: now.Add(time.Hour),
		})
	}

	pruneQwenWebClientCache(now)

	_, foundExpired := qwenWebClientCache.Load("expired")
	require.False(t, foundExpired)
	count := 0
	qwenWebClientCache.Range(func(_, _ any) bool {
		count++
		return true
	})
	require.LessOrEqual(t, count, qwenWebClientCacheMaxEntries)
}

func TestForwardQwenWebStreamingUpstreamErrorUsesFailoverBeforeCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/chats/new":
			require.Equal(t, server.URL+"/c/new-chat", r.Header.Get("Referer"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"chat_123"}}`))
		case "/api/v2/chat/completions":
			require.Equal(t, "chat_123", r.URL.Query().Get("chat_id"))
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"limited"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	account := &Account{
		ID:       42,
		Name:     "qwen",
		Platform: PlatformAlibaba,
		Type:     AccountTypeCookie,
		Credentials: map[string]any{
			"base_url": server.URL,
			"cookies":  []qwenWebCookie{{Name: "token", Value: "secret"}},
		},
		Extra: map[string]any{"alibaba_account_type": "qwen_web"},
	}
	body := []byte(`{"model":"qwen3.6-plus","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	result, err := (&GatewayService{}).ForwardQwenWebFromChatCompletions(context.Background(), c, account, body)

	require.Nil(t, result)
	var failover *UpstreamFailoverError
	require.True(t, errors.As(err, &failover), "expected UpstreamFailoverError, got %T: %v", err, err)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
	require.NotEqual(t, "text/event-stream", rec.Header().Get("Content-Type"))
}
