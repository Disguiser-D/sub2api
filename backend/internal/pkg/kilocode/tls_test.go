package kilocode

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTLSProfile_MatchesSeedMigration151 锁定内置 Kilo 指纹的字段值。
// 字段值必须与 migration 151 的种子行逐字一致；名称必须与 migration 152
// （重命名为 "Kilo Code (Bun 1.3.14)"）一致——任一处改动都应让此测试失败，
// 提醒同步另一处。
func TestTLSProfile_MatchesSeedMigration151(t *testing.T) {
	p := TLSProfile()

	require.Equal(t, "Kilo Code (Bun 1.3.14)", TLSProfileName)
	require.Equal(t, TLSProfileName, p.Name)
	require.False(t, p.EnableGREASE)

	require.Equal(t, []uint16{4865, 4866, 4867, 49195, 49199, 49196, 49200, 52393, 52392, 49161, 49171, 49162, 49172, 156, 157, 47, 53}, p.CipherSuites)
	require.Len(t, p.CipherSuites, 17)
	require.Equal(t, []uint16{29, 23, 24}, p.Curves)
	require.Equal(t, []uint16{0}, p.PointFormats)
	require.Equal(t, []uint16{1027, 2052, 1025, 1283, 2053, 1281, 2054, 1537, 513}, p.SignatureAlgorithms)
	require.Equal(t, []string{"http/1.1"}, p.ALPNProtocols)
	require.Equal(t, []uint16{772, 771}, p.SupportedVersions)
	require.Equal(t, []uint16{29}, p.KeyShareGroups)
	require.Equal(t, []uint16{1}, p.PSKModes)
	require.Equal(t, []uint16{0, 23, 65281, 10, 11, 35, 16, 5, 13, 18, 51, 45, 43, 21}, p.Extensions)
	require.Len(t, p.Extensions, 14)
}

// TestTLSProfile_ReturnsFreshInstance 确认每次返回独立实例，切片不共享底层数组，
// 避免某个请求路径意外修改影响后续请求。
func TestTLSProfile_ReturnsFreshInstance(t *testing.T) {
	a := TLSProfile()
	b := TLSProfile()
	require.NotSame(t, a, b)

	a.CipherSuites[0] = 0
	require.Equal(t, uint16(4865), b.CipherSuites[0], "切片底层数组不应共享")
}
