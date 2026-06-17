package dto

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestAccountFromServiceShallow_IncludesVolcengineTLSFields(t *testing.T) {
	src := &service.Account{
		ID:       1,
		Name:     "volcengine",
		Platform: service.PlatformVolcengine,
		Type:     service.AccountTypeAPIKey,
		Extra: map[string]any{
			"enable_tls_fingerprint":     true,
			"tls_fingerprint_profile_id": 2,
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)
	require.NotNil(t, got.EnableTLSFingerprint)
	require.True(t, *got.EnableTLSFingerprint)
	require.NotNil(t, got.TLSFingerprintProfileID)
	require.Equal(t, int64(2), *got.TLSFingerprintProfileID)
}
