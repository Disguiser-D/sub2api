// Package kilocode holds the request fingerprint used to impersonate the
// Kilo Code client when forwarding to Volcengine (火山方舟) Agent/Coding Plan.
//
// Why this exists: the Volcengine Coding Plan quota may only be consumed by
// real AI coding tools, not by raw API calls. So sub2api must make its upstream
// request look exactly like one Kilo Code would send. Kilo Code (both the
// opencode-based "Kilo CLI" and the migrated VS Code extension) talks to
// Volcengine over the OpenAI-compatible endpoint (/api/coding/v3/chat/completions)
// via the Vercel AI SDK (@ai-sdk/openai-compatible).
//
// Fingerprint facts derived from the Kilo Code source (D:\proj\kilocode,
// version 7.3.46):
//   - opencode sets request headers in packages/opencode/src/session/llm.ts.
//     For a non-"anthropic", non-"kilo" provider (a custom "volcengine"
//     provider) it sends: x-session-affinity, User-Agent, and DEFAULT_HEADERS
//     (HTTP-Referer + X-Title). DEFAULT_HEADERS is defined in
//     packages/opencode/src/kilocode/const.ts.
//   - The AI SDK would append a "ai-sdk/openai-compatible/<ver> runtime/<rt>"
//     suffix to its own config-level User-Agent, but opencode passes User-Agent
//     as a PER-CALL header, and @ai-sdk/openai-compatible combines headers with
//     combineHeaders(config, perCall) where per-call wins. So the User-Agent on
//     the wire is simply "Kilo-Code/<version>".
//   - Body is OpenAI Chat Completions, max output tokens capped at 32000
//     (OUTPUT_TOKEN_MAX in packages/opencode/src/provider/transform.ts), always
//     streamed with stream_options.include_usage.
//
// IMPORTANT (verified against the Kilo 7.3.46 source + live captures): BOTH
// client variants egress through the SAME bundled Bun runtime, so they emit the
// same HTTP headers/body AND the same TLS fingerprint:
//   - Kilo CLI (packages/opencode) IS the Bun binary.
//   - The VS Code extension does NOT make provider calls from Node — it spawns
//     that compiled Bun binary as a child process ("kilo serve",
//     packages/kilo-vscode/src/services/cli-backend/server-manager.ts) and the
//     Bun process makes the HTTPS calls via Bun's native fetch (BoringSSL).
// So there is exactly ONE Kilo TLS fingerprint (Bun 1.3.14; see tls.go), not a
// Node one and a Bun one. The Variant below is kept only as a label and as a
// hook for any FUTURE header divergence — it does NOT change the TLS fingerprint
// (ResolveTLSProfile ignores it; both resolve to the same Bun profile).
package kilocode

// Version is the Kilo Code release impersonated by default (monorepo version
// shared by the CLI and the VS Code extension).
const Version = "7.3.46"

// OutputTokenMax mirrors opencode's OUTPUT_TOKEN_MAX. The egress body caps
// max_tokens at this value, matching what Kilo Code sends.
const OutputTokenMax = 32000

// DEFAULT_HEADERS values shared by both variants
// (packages/opencode/src/kilocode/const.ts).
const (
	HeaderReferer = "https://kilocode.ai" // HTTP-Referer
	HeaderTitle   = "Kilo Code"           // X-Title
)

// Variant identifies which Kilo Code client to impersonate.
type Variant string

const (
	// VariantCLI is the opencode-based "Kilo CLI" (this is "OpenCode" in
	// Volcengine's supported-tools list); JS runtime is Bun.
	VariantCLI Variant = "cli"
	// VariantVSCode is the Kilo Code VS Code extension. It spawns the same
	// compiled Bun binary ("kilo serve") to reach the provider, so its outbound
	// runtime is ALSO Bun (not the Node extension host).
	VariantVSCode Variant = "vscode"
)

// Profile is the impersonation fingerprint for one Kilo variant.
//
// UserAgent/Referer/Title map directly to outgoing headers. Runtime is purely
// informational: both variants reach the provider through the bundled Bun
// runtime, so header/body output AND the TLS fingerprint are identical across
// variants.
type Profile struct {
	Variant   Variant
	UserAgent string
	Referer   string
	Title     string
	Runtime   string // always "bun" today — informational only; not used to pick TLS
}

func defaultUserAgent() string { return "Kilo-Code/" + Version }

var profiles = map[Variant]Profile{
	VariantCLI: {
		Variant:   VariantCLI,
		UserAgent: defaultUserAgent(),
		Referer:   HeaderReferer,
		Title:     HeaderTitle,
		Runtime:   "bun",
	},
	VariantVSCode: {
		Variant:   VariantVSCode,
		UserAgent: defaultUserAgent(),
		Referer:   HeaderReferer,
		Title:     HeaderTitle,
		Runtime:   "bun", // VS Code extension spawns the bundled Bun binary ("kilo serve")
	},
}

// ProfileFor returns the fingerprint profile for the given variant string,
// defaulting to the CLI profile for empty/unknown values.
func ProfileFor(variant string) Profile {
	if p, ok := profiles[Variant(variant)]; ok {
		return p
	}
	return profiles[VariantCLI]
}

// NormalizeVariant returns a known variant string, defaulting to the CLI.
func NormalizeVariant(variant string) string {
	if _, ok := profiles[Variant(variant)]; ok {
		return variant
	}
	return string(VariantCLI)
}
