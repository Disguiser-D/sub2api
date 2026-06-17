//go:build integration

package kilocode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

// 期望的出口指纹：真实 Bun 1.3.14（Kilo Code 7.3.46 内置运行时）的 fetch 抓包值。
const (
	wantJA3 = "d871d02cecbde59abbf8f4806134addf"
	wantJA4 = "t13d1714h1_5b57614c22b0_43ade6aba3df"
)

// TestKiloTLSProfile_EgressMatchesBun1314 驱动 sub2api 真实的 uTLS dialer（使用
// kilocode.TLSProfile()）请求一个 JA3/JA4 采集端，断言服务端观测到的指纹与真实
// Bun 1.3.14 完全一致。这是「主动验证伪装在出口处真的成立」的回归测试——成功的
// 上游响应不能证明伪装成立，必须核对出口指纹本身。
//
// 依赖外部采集端，默认跳过。手动运行：
//
//	TLSFINGERPRINT_CAPTURE_URL=https://<collector> \
//	TLSFINGERPRINT_CAPTURE_TOKEN=<token> \
//	go test -tags=integration -run TestKiloTLSProfile_Egress -v ./internal/pkg/kilocode/...
//
// 采集端需返回 tls-fingerprint-web 的 JSON 形态（ja3_hash / ja4 等）并接受
// Authorization: Bearer <token>。
func TestKiloTLSProfile_EgressMatchesBun1314(t *testing.T) {
	captureURL := strings.TrimSpace(os.Getenv("TLSFINGERPRINT_CAPTURE_URL"))
	if captureURL == "" {
		t.Skip("跳过出口指纹验证：未设置 TLSFINGERPRINT_CAPTURE_URL")
	}
	token := strings.TrimSpace(os.Getenv("TLSFINGERPRINT_CAPTURE_TOKEN"))

	profile := TLSProfile()
	dialer := tlsfingerprint.NewDialer(profile, nil)
	client := &http.Client{
		Transport: &http.Transport{DialTLSContext: dialer.DialTLSContext},
		Timeout:   15 * time.Second,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, captureURL, strings.NewReader(`{"model":"test"}`))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "Kilo-Code/7.3.46")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	var fp struct {
		JA3Hash string `json:"ja3_hash"`
		JA4     string `json:"ja4"`
	}
	if err := json.Unmarshal(body, &fp); err != nil {
		t.Fatalf("parse response (%s): %v", string(body), err)
	}

	t.Logf("profile=%q  observed JA3=%s  JA4=%s", profile.Name, fp.JA3Hash, fp.JA4)
	if fp.JA3Hash != wantJA3 {
		t.Errorf("JA3 mismatch: got %s, want %s (real Bun 1.3.14)", fp.JA3Hash, wantJA3)
	}
	if fp.JA4 != wantJA4 {
		t.Errorf("JA4 mismatch: got %s, want %s (real Bun 1.3.14)", fp.JA4, wantJA4)
	}
}
