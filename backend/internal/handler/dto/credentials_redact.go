// Package dto provides data transfer objects for HTTP handlers.
package dto

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// RedactCredentials 复制一份 in，剥离 service.SensitiveCredentialKeys 列出的所有敏感子键，
// 并产出一个 has_<key> 状态 map 表示哪些敏感键存在且非零值。
//
// 输入 nil 时返回 nil, nil（避免响应里出现空对象）。
// 不修改入参；调用方拿到的 out 可安全序列化进 JSON 返回前端。
func RedactCredentials(in map[string]any) (out map[string]any, status map[string]bool) {
	if in == nil {
		return nil, nil
	}
	out = make(map[string]any, len(in))
	for k, v := range in {
		if service.IsSensitiveCredentialKey(k) {
			if isCredentialValuePresent(v) {
				if status == nil {
					status = make(map[string]bool, 4)
				}
				status["has_"+k] = true
			}
			continue
		}
		out[k] = v
	}
	return out, status
}

// MaskedCredentials returns display-safe masks for selected sensitive credentials.
// Only api_key is exposed here because account edit forms need a recognizable
// saved-key placeholder; other secret types stay presence-only.
func MaskedCredentials(in map[string]any) map[string]string {
	if in == nil {
		return nil
	}
	raw, ok := in["api_key"].(string)
	if !ok {
		return nil
	}
	masked := MaskCredentialString(raw)
	if masked == "" {
		return nil
	}
	return map[string]string{"api_key": masked}
}

// MaskCredentialString keeps a small prefix/suffix and replaces the middle with
// asterisks. Short values reveal only the prefix.
func MaskCredentialString(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	n := len(trimmed)
	if n <= 4 {
		return strings.Repeat("*", n)
	}
	if n <= 12 {
		return trimmed[:4] + strings.Repeat("*", n-4)
	}
	return trimmed[:6] + strings.Repeat("*", n-10) + trimmed[n-4:]
}

// isCredentialValuePresent 判断值是否"存在且非零"。空字符串、nil、false 均视为未配置；
// 其余非零类型（数字、对象、字符串等）视为已配置。
func isCredentialValuePresent(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	default:
		return true
	}
}
