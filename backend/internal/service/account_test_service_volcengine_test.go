package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kilocode"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type volcengineAccountTestRepo struct {
	AccountRepository
	account     *Account
	setErrorID  int64
	setErrorMsg string
}

func (r *volcengineAccountTestRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.account != nil && r.account.ID == id {
		return r.account, nil
	}
	return nil, errors.New("account not found")
}

func (r *volcengineAccountTestRepo) SetError(_ context.Context, id int64, errorMsg string) error {
	r.setErrorID = id
	r.setErrorMsg = errorMsg
	return nil
}

type volcengineAccountTestUpstream struct {
	lastReq     *http.Request
	lastBody    []byte
	lastProfile *tlsfingerprint.Profile
	resp        *http.Response
	err         error
}

func (u *volcengineAccountTestUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return nil, errors.New("unexpected non-TLS upstream request")
}

func (u *volcengineAccountTestUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	u.lastReq = req
	u.lastProfile = profile
	if req != nil && req.Body != nil {
		body, _ := io.ReadAll(req.Body)
		u.lastBody = body
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	if u.err != nil {
		return nil, u.err
	}
	return u.resp, nil
}

func newVolcengineAccountTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/300/test", nil)
	c.Request.Header.Set("session_id", "ses_test")
	return c, rec
}

func TestAccountTestService_VolcengineUsesKiloGatewayShape(t *testing.T) {
	c, recorder := newVolcengineAccountTestContext()

	upstreamBody := strings.Join([]string{
		`data: {"id":"chatcmpl_test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"pong"},"finish_reason":null}]}`,
		"",
		`data: {"id":"chatcmpl_test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	upstream := &volcengineAccountTestUpstream{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	account := &Account{
		ID:          300,
		Platform:    PlatformVolcengine,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-ark-test",
			"base_url": "https://ark.example/api/coding/v3",
		},
		Extra: map[string]any{"enable_tls_fingerprint": true},
	}
	svc := &AccountTestService{
		accountRepo:         &volcengineAccountTestRepo{account: account},
		httpUpstream:        upstream,
		tlsFPProfileService: &TLSFingerprintProfileService{},
	}

	err := svc.TestAccountConnection(c, account.ID, "doubao-seed-2.0-lite", "hi", "")
	require.NoError(t, err)
	require.NotNil(t, upstream.lastReq)
	require.Equal(t, "https://ark.example/api/coding/v3/chat/completions", upstream.lastReq.URL.String())
	require.Equal(t, "application/json", getHeaderRaw(upstream.lastReq.Header, "Content-Type"))
	require.Equal(t, "Bearer sk-ark-test", getHeaderRaw(upstream.lastReq.Header, "Authorization"))
	require.Equal(t, "Kilo-Code/7.3.46", getHeaderRaw(upstream.lastReq.Header, "User-Agent"))
	require.Equal(t, "https://kilocode.ai", getHeaderRaw(upstream.lastReq.Header, "HTTP-Referer"))
	require.Equal(t, "Kilo Code", getHeaderRaw(upstream.lastReq.Header, "X-Title"))
	require.Equal(t, "ses_test", getHeaderRaw(upstream.lastReq.Header, "x-session-affinity"))
	require.Empty(t, getHeaderRaw(upstream.lastReq.Header, "X-Stainless-Lang"))

	require.Equal(t, "doubao-seed-2.0-lite", gjson.GetBytes(upstream.lastBody, "model").String())
	require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool())
	require.True(t, gjson.GetBytes(upstream.lastBody, "stream_options.include_usage").Bool())
	require.Equal(t, "user", gjson.GetBytes(upstream.lastBody, "messages.0.role").String())
	require.Equal(t, "hi", gjson.GetBytes(upstream.lastBody, "messages.0.content").String())

	require.NotNil(t, upstream.lastProfile)
	require.Equal(t, kilocode.TLSProfileName, upstream.lastProfile.Name)
	require.Equal(t, kilocode.TLSProfile().CipherSuites, upstream.lastProfile.CipherSuites)

	body := recorder.Body.String()
	require.Contains(t, body, "pong")
	require.Contains(t, body, `"success":true`)
}
