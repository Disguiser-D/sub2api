package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type modelsListCandidateGroupRepoStub struct {
	GroupRepository

	group Group
}

func (s modelsListCandidateGroupRepoStub) GetByIDLite(context.Context, int64) (*Group, error) {
	group := s.group
	return &group, nil
}

type modelsListCandidateAccountRepoStub struct {
	AccountRepository

	accounts []Account
}

func (s modelsListCandidateAccountRepoStub) ListSchedulableByGroupID(context.Context, int64) ([]Account, error) {
	out := make([]Account, len(s.accounts))
	copy(out, s.accounts)
	return out, nil
}

func TestAdminServiceGetGroupModelsListCandidates_QwenWebIncludesMappedModels(t *testing.T) {
	svc := &adminServiceImpl{
		groupRepo: modelsListCandidateGroupRepoStub{
			group: Group{ID: 1, Platform: PlatformAlibaba},
		},
		accountRepo: modelsListCandidateAccountRepoStub{
			accounts: []Account{
				{
					ID:       1,
					Platform: PlatformAlibaba,
					Type:     AccountTypeCookie,
					Credentials: map[string]any{
						"model_mapping": map[string]any{
							"qwen-custom":  "qwen-custom",
							"qwen3.6-plus": "qwen3.6-plus",
						},
					},
					Extra: map[string]any{"alibaba_account_type": "qwen_web"},
				},
			},
		},
	}

	models, err := svc.GetGroupModelsListCandidates(context.Background(), 1, "")

	require.NoError(t, err)
	require.Contains(t, models, "qwen-custom")
	require.Contains(t, models, "qwen3.6-plus")
	require.NotContains(t, models, "claude-sonnet-4-5")
}
