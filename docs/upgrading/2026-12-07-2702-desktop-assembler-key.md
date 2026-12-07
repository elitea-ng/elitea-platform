# Desktop app: per-device assembler key after sign-in (#2702, ADR-0058)

**What changes.**

- A signed release build of the desktop app makes one Ed25519 key per
  device on the first sign-in, keeps its private half in the OS keystore
  (the macOS Keychain, the Windows Credential Manager) and registers the
  public half with `PUT /api/v2/auth/native/devices/{device_id}/assembler_key`
  (the route of #2556). It registers again when the session names another
  device, and deletes the key on sign-out, on wipe and when the device
  session ends (a revoked device).
- Each local-turn model request (`/llm/v1/chat/completions`) of such a build
  carries two more headers: `X-Elitea-Part-Kinds` (the kind of every
  message) and `X-Elitea-Assembler-Signature` (an Ed25519 signature over the
  device id, the execution id, the SHA-256 of the exact body and the part
  kinds). The gateway does not check them yet (a later release, #2573); a
  request without them is handled exactly as before.
- Debug and ad-hoc builds, Linux builds (no keystore backend yet) and a
  keystore that refuses get no key and send unsigned requests.
- The key is never written to `credentials.json`, never logged and never
  readable through any app command.

**Who is affected.** People on the signed macOS and Windows desktop app.
On macOS the Keychain may ask once to let the app keep its key. A dismissed
prompt is asked again after ten minutes, not on every request; requests
are unsigned meanwhile.

**What to do.**

- Nothing for administrators. Each registration writes the audit event of
  #2556 (device and key id), so a fleet of desktops adds one audit row per
  device after its next sign-in or launch.
- Release engineering and brand repositories: the packaging actions
  (`.github/actions/desktop-macos-package`, `desktop-windows-package`) set
  `ELITEA_DESKTOP_SIGNED_RELEASE=1` at build time only when they sign the
  app; an unsigned or debug build holds no key. A build pipeline of your
  own that signs the app must set it the same way.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/content-controls.mdx`
  (Desktop assembler key) and `apps/elitea-desktop/README.md` (Security
  model).
