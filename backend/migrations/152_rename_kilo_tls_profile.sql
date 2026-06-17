-- Migration: 152_rename_kilo_tls_profile
-- Rename the bundled Kilo Code TLS fingerprint seed row to reflect what it
-- ACTUALLY is. Migration 151 seeded it as "Kilo Code (Node.js 24.x)" with a
-- description claiming the Kilo CLI runs on Bun and "needs a separate capture".
-- That was wrong:
--
--   * Both Kilo variants reach the provider through the SAME bundled Bun 1.3.14
--     runtime. The VS Code extension does NOT call from Node — it spawns the
--     compiled Bun binary ("kilo serve"), which makes the HTTPS calls.
--   * The seeded fingerprint values are a byte-for-byte match for REAL Bun 1.3.14
--     fetch (verified end-to-end: real Bun capture == this profile == sub2api
--     uTLS egress, all JA3 d871d02c / JA4 t13d1714h1). Bun's fetch is GREASE-off,
--     no cert-compression, ALPN http/1.1-only — it is NOT a Node/OpenSSL nor a
--     Chrome/BoringSSL fingerprint, despite the old "Node.js 24.x" name.
--
-- We can't edit 151 (migrations are checksum-verified once applied), so this
-- migration renames the existing row in place. Values are unchanged and remain
-- correct; only name + description are corrected.
--
-- Source of truth: kilocode.TLSProfile()/kilocode.TLSProfileName
-- (backend/internal/pkg/kilocode/tls.go). Frontend selects it by name via
-- VOLCENGINE_DEFAULT_TLS_PROFILE_NAME (CreateAccountModal.vue). Keep all three
-- in sync.
--
-- Idempotent: re-running after the rename matches no rows. The NOT EXISTS guard
-- avoids a unique(name) conflict if an admin already created a row with the new
-- name by hand. On a fresh DB, 151 inserts the old name first and this migration
-- immediately renames it, so the end state is identical everywhere.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

UPDATE tls_fingerprint_profiles
SET
    name = 'Kilo Code (Bun 1.3.14)',
    description = 'Bundled TLS fingerprint impersonating the Kilo Code runtime (Bun 1.3.14 — the JS runtime Kilo 7.3.46 bundles). Default for Volcengine 火山方舟 accounts. Both the Kilo CLI and the VS Code extension egress through this same Bun runtime, so they share this one fingerprint. JA3 d871d02cecbde59abbf8f4806134addf, JA4 t13d1714h1_5b57614c22b0_43ade6aba3df (GREASE off, no cert compression, ALPN http/1.1).'
WHERE name = 'Kilo Code (Node.js 24.x)'
  AND NOT EXISTS (
      SELECT 1 FROM tls_fingerprint_profiles WHERE name = 'Kilo Code (Bun 1.3.14)'
  );
