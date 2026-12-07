# Desktop devices: assembler key registration and revocation (#2556, ADR-0058)

**What changes.**

- A desktop device can register one Ed25519 public key, its assembler key,
  with `PUT /api/v2/auth/native/devices/{device_id}/assembler_key`, and read
  its id back with `GET` (client contract 1.83). Only the device's own
  session may call them; a mobile device, a browser session and a personal
  access token are refused, and another device answers 404.
- Revoking a device deletes its key: a revocation by the person or an
  administrator, a reused refresh token, sign-out, deactivating the person,
  and the scheduler's idle expiry of device sessions.
- Each registration writes an audit event with the device and the key id.
- Shared migration `0333_native_device_assembler_keys.sql` adds the table
  `elitea_auth.native_device_assembler_keys` (one row per device session,
  deleted with it). It is additive and runs on Main's start as usual.
- The gateway does not check the key yet and the desktop app does not
  register one yet; both come in later releases.

**Who is affected.** Installs with a native client registered. Nothing
changes for a person until the desktop app registers its key.

**What to do.**

- Nothing. Upgrade Main and the scheduler together, so the scheduler's idle
  expiry removes the key of the sessions it expires.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/content-controls.mdx`
  (Desktop assembler key).
