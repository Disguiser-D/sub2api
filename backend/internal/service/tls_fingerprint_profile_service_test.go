package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kilocode"
	"github.com/stretchr/testify/require"
)

func tlsEnabledVolcengineAccount() *Account {
	return &Account{
		Platform:    PlatformVolcengine,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "k"},
		Extra:       map[string]any{"enable_tls_fingerprint": true},
	}
}

func tlsEnabledAnthropicOAuthAccount() *Account {
	return &Account{
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"enable_tls_fingerprint": true},
	}
}

// TestDefaultTLSProfileFor 覆盖「TLS 开但未绑/查不到 profile」时的平台分流兜底。
func TestDefaultTLSProfileFor(t *testing.T) {
	t.Run("volcengine 回退到内置 Kilo 指纹", func(t *testing.T) {
		p := defaultTLSProfileFor(tlsEnabledVolcengineAccount())
		require.NotNil(t, p)
		require.Equal(t, kilocode.TLSProfileName, p.Name)
		require.Equal(t, kilocode.TLSProfile().CipherSuites, p.CipherSuites)
		require.NotEmpty(t, p.Extensions)
	})

	t.Run("非 volcengine 用通用内置默认", func(t *testing.T) {
		p := defaultTLSProfileFor(tlsEnabledAnthropicOAuthAccount())
		require.NotNil(t, p)
		require.Equal(t, "Built-in Default (Node.js 24.x)", p.Name)
		require.Empty(t, p.CipherSuites, "通用默认不带显式 cipher，由 dialer 填充")
	})
}

// TestResolveTLSProfile_VolcengineUnboundFallback 端到端验证 ResolveTLSProfile：
// 空缓存（无可绑定 profile）下，Volcengine 启用应回退到 Kilo 而非 Claude Code 默认。
func TestResolveTLSProfile_VolcengineUnboundFallback(t *testing.T) {
	svc := &TLSFingerprintProfileService{} // 空 localCache → 任何 id 都查不到

	t.Run("volcengine 启用且未绑 → Kilo", func(t *testing.T) {
		p := svc.ResolveTLSProfile(tlsEnabledVolcengineAccount())
		require.NotNil(t, p)
		require.Equal(t, kilocode.TLSProfileName, p.Name)
	})

	t.Run("anthropic oauth 启用且未绑 → 通用默认", func(t *testing.T) {
		p := svc.ResolveTLSProfile(tlsEnabledAnthropicOAuthAccount())
		require.NotNil(t, p)
		require.Equal(t, "Built-in Default (Node.js 24.x)", p.Name)
	})

	t.Run("TLS 关 → nil", func(t *testing.T) {
		acc := &Account{
			Platform:    PlatformVolcengine,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k"},
			Extra:       map[string]any{},
		}
		require.Nil(t, svc.ResolveTLSProfile(acc))
	})
}
