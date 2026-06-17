package service

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
)

func volcPtrInt(v int) *int           { return &v }
func volcPtrFloat(v float64) *float64 { return &v }
func strContent(s string) []byte      { b, _ := json.Marshal(s); return b }

func TestBuildVolcengineKiloBody_Shape(t *testing.T) {
	cc := &apicompat.ChatCompletionsRequest{
		Model:     "claude-sonnet-4-5", // should be overridden by the egress model
		MaxTokens: volcPtrInt(8000),
		Messages: []apicompat.ChatMessage{
			{Role: "system", Content: strContent("you are helpful")},
			{Role: "user", Content: strContent("hi")},
		},
	}

	raw, err := buildVolcengineKiloBody(cc, "ark-code-latest")
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))

	require.Equal(t, "ark-code-latest", body["model"])
	require.EqualValues(t, 8000, body["max_tokens"], "max_tokens follows the caller verbatim")
	require.Equal(t, true, body["stream"])
	so, ok := body["stream_options"].(map[string]any)
	require.True(t, ok, "stream_options present")
	require.Equal(t, true, so["include_usage"])
	msgs, ok := body["messages"].([]any)
	require.True(t, ok)
	require.Len(t, msgs, 2)

	// Field order must match @ai-sdk/openai-compatible getArgs so the wire bytes
	// look like a real Kilo Code request.
	s := string(raw)
	idxModel := strings.Index(s, `"model"`)
	idxMax := strings.Index(s, `"max_tokens"`)
	idxMsgs := strings.Index(s, `"messages"`)
	idxStream := strings.Index(s, `"stream":`)
	idxStreamOpts := strings.Index(s, `"stream_options"`)
	require.True(t, idxModel >= 0 && idxModel < idxMax, "model before max_tokens")
	require.True(t, idxMax < idxMsgs, "max_tokens before messages")
	require.True(t, idxMsgs < idxStream, "messages before stream")
	require.True(t, idxStream < idxStreamOpts, "stream before stream_options")
}

func TestBuildVolcengineKiloBody_MaxTokensPassthrough(t *testing.T) {
	cases := []struct {
		name    string
		in      *int
		comp    *int
		want    float64
		present bool
	}{
		{"unset omits the field", nil, nil, 0, false},
		{"value honored as-is", volcPtrInt(5000), nil, 5000, true},
		{"over 32000 not clamped", volcPtrInt(100000), nil, 100000, true},
		{"max_completion_tokens honored", nil, volcPtrInt(4096), 4096, true},
		{"zero omits the field", volcPtrInt(0), nil, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cc := &apicompat.ChatCompletionsRequest{
				Model:               "x",
				MaxTokens:           tc.in,
				MaxCompletionTokens: tc.comp,
				Messages:            []apicompat.ChatMessage{{Role: "user", Content: strContent("hi")}},
			}
			raw, err := buildVolcengineKiloBody(cc, "ark-code-latest")
			require.NoError(t, err)
			var body map[string]any
			require.NoError(t, json.Unmarshal(raw, &body))
			got, present := body["max_tokens"]
			require.Equal(t, tc.present, present, "max_tokens presence")
			if tc.present {
				require.EqualValues(t, tc.want, got)
			}
		})
	}
}

func TestBuildVolcengineKiloBody_ReasoningEffortPassthrough(t *testing.T) {
	cc := &apicompat.ChatCompletionsRequest{
		Model:           "x",
		ReasoningEffort: "high",
		Messages:        []apicompat.ChatMessage{{Role: "user", Content: strContent("hi")}},
	}
	raw, err := buildVolcengineKiloBody(cc, "ark-code-latest")
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	require.Equal(t, "high", body["reasoning_effort"], "reasoning_effort forwarded verbatim")

	// Unset → field omitted (omitempty).
	cc.ReasoningEffort = ""
	raw, err = buildVolcengineKiloBody(cc, "ark-code-latest")
	require.NoError(t, err)
	body = map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &body))
	_, ok := body["reasoning_effort"]
	require.False(t, ok, "reasoning_effort omitted when unset")
}

func TestBuildVolcengineKiloBody_PassesThroughSamplingAndTools(t *testing.T) {
	cc := &apicompat.ChatCompletionsRequest{
		Model:       "x",
		Temperature: volcPtrFloat(0.3),
		TopP:        volcPtrFloat(0.9),
		Messages:    []apicompat.ChatMessage{{Role: "user", Content: strContent("hi")}},
		Tools: []apicompat.ChatTool{{
			Type:     "function",
			Function: &apicompat.ChatFunction{Name: "read_file", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
		ToolChoice: json.RawMessage(`"auto"`),
	}
	raw, err := buildVolcengineKiloBody(cc, "ark-code-latest")
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	require.EqualValues(t, 0.3, body["temperature"])
	require.EqualValues(t, 0.9, body["top_p"])
	require.Equal(t, "auto", body["tool_choice"])
	tools, ok := body["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 1)
}

func volcengineTestAccount(variant, ua string) *Account {
	extra := map[string]any{}
	if variant != "" {
		extra["kilo_variant"] = variant
	}
	if ua != "" {
		extra["user_agent"] = ua
	}
	return &Account{
		Platform:    PlatformVolcengine,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-ark-test"},
		Extra:       extra,
	}
}

func TestApplyKiloVolcengineHeaders_CLIFingerprint(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://ark.cn-beijing.volces.com/api/coding/v3/chat/completions", nil)
	require.NoError(t, err)

	applyKiloVolcengineHeaders(req, volcengineTestAccount("cli", ""), "ses_abc123")

	require.Equal(t, "application/json", getHeaderRaw(req.Header, "Content-Type"))
	require.Equal(t, "Bearer sk-ark-test", getHeaderRaw(req.Header, "Authorization"))
	require.Equal(t, "Kilo-Code/7.3.46", getHeaderRaw(req.Header, "User-Agent"))
	require.Equal(t, "https://kilocode.ai", getHeaderRaw(req.Header, "HTTP-Referer"))
	require.Equal(t, "Kilo Code", getHeaderRaw(req.Header, "X-Title"))
	require.Equal(t, "ses_abc123", getHeaderRaw(req.Header, "x-session-affinity"))

	// HTTP-Referer must keep its exact wire casing, not Go canonical "Http-Referer".
	_, canonical := req.Header["Http-Referer"]
	require.False(t, canonical, "must not store canonical Http-Referer")
	_, rawKey := req.Header["HTTP-Referer"]
	require.True(t, rawKey, "must store raw HTTP-Referer casing")
}

func TestApplyKiloVolcengineHeaders_VSCodeMatchesCLIAtHTTPLayer(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://x/chat/completions", nil)
	require.NoError(t, err)
	applyKiloVolcengineHeaders(req, volcengineTestAccount("vscode", ""), "ses_1")
	// Both variants run the opencode core and emit the same wire User-Agent.
	require.Equal(t, "Kilo-Code/7.3.46", getHeaderRaw(req.Header, "User-Agent"))
}

func TestApplyKiloVolcengineHeaders_UserAgentOverride(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://x/chat/completions", nil)
	require.NoError(t, err)
	applyKiloVolcengineHeaders(req, volcengineTestAccount("cli", "Kilo-Code/9.9.9 custom"), "")
	require.Equal(t, "Kilo-Code/9.9.9 custom", getHeaderRaw(req.Header, "User-Agent"))
	// No session id => no affinity header.
	require.Empty(t, getHeaderRaw(req.Header, "x-session-affinity"))
}

func TestAccountVolcengineGetters_Defaults(t *testing.T) {
	acc := volcengineTestAccount("", "")
	require.Equal(t, "https://ark.cn-beijing.volces.com/api/coding/v3", acc.GetVolcengineBaseURL())
	require.Equal(t, "doubao-seed-2.0-code", acc.GetVolcengineModel())
	require.Equal(t, "vscode", acc.GetVolcengineKiloVariant())
	require.Equal(t, "sk-ark-test", acc.GetVolcengineAPIKey())

	custom := &Account{
		Platform:    PlatformVolcengine,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "k", "base_url": "https://example.com/api/coding/v3/"},
		Extra:       map[string]any{"model": "doubao-seed-code-preview-latest", "kilo_variant": "vscode"},
	}
	require.Equal(t, "https://example.com/api/coding/v3", custom.GetVolcengineBaseURL(), "trailing slash trimmed")
	require.Equal(t, "doubao-seed-code-preview-latest", custom.GetVolcengineModel())
	require.Equal(t, "vscode", custom.GetVolcengineKiloVariant())
}

func volcengineMappingAccount(mapping map[string]any) *Account {
	return &Account{
		Platform:    PlatformVolcengine,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "k", "model_mapping": mapping},
	}
}

func TestResolveVolcengineUpstreamModel(t *testing.T) {
	t.Run("empty request falls back to default", func(t *testing.T) {
		acc := volcengineTestAccount("", "")
		require.Equal(t, "doubao-seed-2.0-code", resolveVolcengineUpstreamModel(acc, ""))
		require.Equal(t, "doubao-seed-2.0-code", resolveVolcengineUpstreamModel(acc, "   "))
	})

	t.Run("empty request uses configured default model", func(t *testing.T) {
		acc := &Account{
			Platform:    PlatformVolcengine,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k"},
			Extra:       map[string]any{"model": "kimi-k2.6"},
		}
		require.Equal(t, "kimi-k2.6", resolveVolcengineUpstreamModel(acc, ""))
	})

	t.Run("allow-all passes through requested model", func(t *testing.T) {
		acc := volcengineTestAccount("", "")
		require.Equal(t, "deepseek-v4-pro", resolveVolcengineUpstreamModel(acc, "deepseek-v4-pro"))
		require.Equal(t, "kimi-k2.6", resolveVolcengineUpstreamModel(acc, "kimi-k2.6"))
	})

	t.Run("whitelist identity passes through", func(t *testing.T) {
		acc := volcengineMappingAccount(map[string]any{"doubao-seed-2.0-pro": "doubao-seed-2.0-pro"})
		require.Equal(t, "doubao-seed-2.0-pro", resolveVolcengineUpstreamModel(acc, "doubao-seed-2.0-pro"))
	})

	t.Run("explicit mapping translates client model", func(t *testing.T) {
		acc := volcengineMappingAccount(map[string]any{"claude-opus-4-8": "kimi-k2.6"})
		require.Equal(t, "kimi-k2.6", resolveVolcengineUpstreamModel(acc, "claude-opus-4-8"))
	})

	t.Run("wildcard mapping translates client model", func(t *testing.T) {
		acc := volcengineMappingAccount(map[string]any{"claude-*": "doubao-seed-2.0-code"})
		require.Equal(t, "doubao-seed-2.0-code", resolveVolcengineUpstreamModel(acc, "claude-opus-4-8"))
	})
}

func TestIsModelSupportedByAccount_Volcengine(t *testing.T) {
	svc := &GatewayService{}

	t.Run("empty whitelist serves curated Ark models only", func(t *testing.T) {
		acc := volcengineTestAccount("", "")
		require.True(t, svc.isModelSupportedByAccount(acc, "doubao-seed-2.0-code"))
		require.True(t, svc.isModelSupportedByAccount(acc, "deepseek-v4-pro"))
		require.True(t, svc.isModelSupportedByAccount(acc, "kimi-k2.6"))
		// 空 model 放行（走账号默认模型）。
		require.True(t, svc.isModelSupportedByAccount(acc, ""))
		// 外来 / Claude 模型名不受支持 → 调度阶段失败，不会被静默转发到上游。
		require.False(t, svc.isModelSupportedByAccount(acc, "claude-opus-4-8"))
		require.False(t, svc.isModelSupportedByAccount(acc, "gpt-5.2"))
		require.False(t, svc.isModelSupportedByAccount(acc, "totally-unknown"))
	})

	t.Run("configured mapping is the allowlist", func(t *testing.T) {
		acc := volcengineMappingAccount(map[string]any{"claude-*": "doubao-seed-2.0-code"})
		// 映射命中的客户端模型受支持。
		require.True(t, svc.isModelSupportedByAccount(acc, "claude-opus-4-8"))
		// 配置了白名单/映射后，集合外的模型不再受支持（即便它是已知 Ark 模型）。
		require.False(t, svc.isModelSupportedByAccount(acc, "glm-5.1"))
	})
}
