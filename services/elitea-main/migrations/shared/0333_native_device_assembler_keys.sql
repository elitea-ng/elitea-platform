-- 0333_native_device_assembler_keys.sql — the desktop assembler key
-- (ADR-0058 §3 Detection points, issue #2556 E9.10a).
--
--   elitea_auth.native_device_assembler_keys   one Ed25519 PUBLIC key per
--                             registered desktop device (a native session of
--                             platform macos, windows or linux). The desktop
--                             signs its local-turn model requests with the
--                             private half, which never leaves its keystore;
--                             the gateway verifies against this key (E9.11).
--                             No private key exists on the server.
--     session_id     the device (elitea_auth.native_sessions.id). ON DELETE
--                    CASCADE: a deleted session leaves no key. A REVOKED
--                    session keeps its row in the registry, so revocation
--                    deletes the key explicitly in its own transaction
--                    (nativeauth revokeFamily).
--     public_key     the 32 bytes of the Ed25519 key.
--     key_id         the hex of the first 8 bytes of SHA-256 of the key: what
--                    an audit row and the device's owner read, never the key.
--     registered_at  when the key was registered or last replaced. One key
--                    per device: a re-registration replaces it, no history.
--
-- Nothing changes for any existing device until the desktop registers a key.
-- No personal data; no permission (the routes are the device owner's own).
CREATE TABLE IF NOT EXISTS elitea_auth.native_device_assembler_keys (
    session_id    uuid        PRIMARY KEY
                              REFERENCES elitea_auth.native_sessions (id) ON DELETE CASCADE,
    public_key    bytea       NOT NULL CHECK (octet_length(public_key) = 32),
    key_id        text        NOT NULL CHECK (key_id ~ '^[0-9a-f]{16}$'),
    registered_at timestamptz NOT NULL DEFAULT now()
);
