-- Migration: 151_seed_tls_fingerprint_profiles
-- Seed the bundled Kilo Code (Node.js / VS Code extension host) TLS fingerprint so
-- operators don't have to capture their own. This row MIRRORS the Go source of truth
-- kilocode.TLSProfile() (backend/internal/pkg/kilocode/tls.go) — keep the two in sync,
-- including the name (kilocode.TLSProfileName) and the frontend constant
-- VOLCENGINE_DEFAULT_TLS_PROFILE_NAME.
--
-- It is the default TLS fingerprint for Volcengine (火山方舟) accounts: on account
-- creation the frontend resolves this row BY NAME and binds its id; at request time
-- GatewayService resolves it via tlsFPProfileService.ResolveTLSProfile(account). If this
-- row is absent (migration not applied), a Volcengine account with TLS enabled but no
-- bound profile still falls back to kilocode.TLSProfile() in code (see
-- service.defaultTLSProfileFor), so the Kilo disguise never silently degrades to the
-- generic Node default (采自 Claude Code, JA3 44f88fca).
--
--   JA3 d871d02cecbde59abbf8f4806134addf
--   JA4 t13d1714h1_5b57614c22b0_43ade6aba3df
--
-- ON CONFLICT (name) DO NOTHING: re-running on an environment where an admin
-- already created a same-named profile leaves it untouched.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

INSERT INTO tls_fingerprint_profiles (
    name,
    description,
    enable_grease,
    cipher_suites,
    curves,
    point_formats,
    signature_algorithms,
    alpn_protocols,
    supported_versions,
    key_share_groups,
    psk_modes,
    extensions
)
VALUES (
    'Kilo Code (Node.js 24.x)',
    'Bundled TLS fingerprint impersonating the Kilo Code runtime (Node.js, VS Code extension host). Default for Volcengine 火山方舟 accounts. Note: the Kilo CLI runs on Bun (BoringSSL) and needs a separate capture.',
    false,
    '[4865, 4866, 4867, 49195, 49199, 49196, 49200, 52393, 52392, 49161, 49171, 49162, 49172, 156, 157, 47, 53]'::jsonb,
    '[29, 23, 24]'::jsonb,
    '[0]'::jsonb,
    '[1027, 2052, 1025, 1283, 2053, 1281, 2054, 1537, 513]'::jsonb,
    '["http/1.1"]'::jsonb,
    '[772, 771]'::jsonb,
    '[29]'::jsonb,
    '[1]'::jsonb,
    '[0, 23, 65281, 10, 11, 35, 16, 5, 13, 18, 51, 45, 43, 21]'::jsonb
)
ON CONFLICT (name) DO NOTHING;
