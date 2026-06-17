package kilocode

import "github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"

// TLSProfileName 是内置 Kilo Code TLS 指纹的规范名称。
// 必须与三方保持一致：
//   - backend/migrations 中的数据库种子行（151 创建、152 重命名为此名）；
//   - 前端 CreateAccountModal.vue 的 VOLCENGINE_DEFAULT_TLS_PROFILE_NAME。
const TLSProfileName = "Kilo Code (Bun 1.3.14)"

// TLSProfile 返回伪装 Kilo Code 运行时的内置 TLS 指纹。
//
// 它是该指纹的权威来源（source of truth）：
//   - migration 151/152 是它在数据库里的镜像，供前端下拉按名选择；
//   - Volcengine 账号「TLS 开启但未绑定/查不到 DB profile」时回退到它
//     （见 service.defaultTLSProfileFor），从而绝不静默退化到 tlsfingerprint
//     包内置的通用默认（采自 Claude Code/Node.js，JA3 44f88fca）。
//
// 字段值采自**真实 Bun 1.3.14** 的 fetch —— 即 Kilo Code 7.3.46 内置的 JS
// 运行时（Kilo CLI 与 VS Code 扩展都通过这同一个 Bun 二进制出网）。已三方校验
// 一致：真实 Bun 1.3.14 抓包 == 本 profile 字节 == sub2api uTLS 出口抓包。
//
//	JA3 d871d02cecbde59abbf8f4806134addf
//	JA4 t13d1714h1_5b57614c22b0_43ade6aba3df
//
// 实测要点（纠正旧注释里「这是 Node/OpenSSL 指纹」的误判）：
//   - Bun 的 fetch 虽走 BoringSSL，但并非 Chrome 形态：GREASE 关闭、无证书压缩
//     (compress_certificate)、无 ALPS；恰好就是这 17 个 OpenSSL 风格密码套件。
//   - ALPN 仅 http/1.1（不协商 h2），故 sub2api 的 uTLS（h1-only）能同时复现
//     JA3 与 JA4，Kilo 这条路径不存在 h2/JA4 缺口。
//   - Bun 1.3.1 与此不同（多一个 ECH 扩展 65037 → JA3 50027c67…）；Kilo 升级
//     内置 Bun 版本时需按 docs/volcengine-kilo-tls-fingerprint.md 重新采集。
//
// 每次返回新实例（切片不共享），避免调用方意外修改影响后续请求。
func TLSProfile() *tlsfingerprint.Profile {
	return &tlsfingerprint.Profile{
		Name:                TLSProfileName,
		EnableGREASE:        false,
		CipherSuites:        []uint16{4865, 4866, 4867, 49195, 49199, 49196, 49200, 52393, 52392, 49161, 49171, 49162, 49172, 156, 157, 47, 53},
		Curves:              []uint16{29, 23, 24},
		PointFormats:        []uint16{0},
		SignatureAlgorithms: []uint16{1027, 2052, 1025, 1283, 2053, 1281, 2054, 1537, 513},
		ALPNProtocols:       []string{"http/1.1"},
		SupportedVersions:   []uint16{772, 771},
		KeyShareGroups:      []uint16{29},
		PSKModes:            []uint16{1},
		Extensions:          []uint16{0, 23, 65281, 10, 11, 35, 16, 5, 13, 18, 51, 45, 43, 21},
	}
}
