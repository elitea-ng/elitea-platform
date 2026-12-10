# No plaintext credentials outside the vault (#2964)

**What changes.**

- A toolkit create or update with a type the catalogue does not describe gets
  400 `unknown toolkit type`. Before, such a toolkit was stored as sent.
- A toolkit or configuration write that puts a credential in a field the type
  does not declare gets 400; the error names the field, never the value.
  Other undeclared fields are kept as before.
- A toolkit write gets 503 when the toolkit catalogue cannot be read.
- The fields a built-in toolkit type marks secret are now sealed into the
  project vault on save, as configuration secret fields already were.
- A new operator command, `elitea-main plaintext-credentials`, reports and
  seals plaintext credentials in stored configuration and toolkit rows.
- The LLM gateway reads `ELITEA_GATEWAY_LITERAL_CREDENTIALS`: `accept`
  (the default) or `reject`. Any other value stops the gateway at start-up.
  The chart sets `llmGateway.env.ELITEA_GATEWAY_LITERAL_CREDENTIALS: "accept"`.

No migration. No stored row changes until you run `seal --apply`.

**Who is affected.** A client that creates toolkits of a type outside the
catalogue, or that puts a credential in an extra field, now gets 400. Every
deployment upgraded from an earlier release may hold plaintext credentials in
stored rows; nothing breaks while the gateway mode is `accept`.

**What to do.**

1. Run the report in an elitea-main pod (it uses the pod's `DATABASE_URL`):

   ```bash
   elitea-main plaintext-credentials report
   ```

   It lists the project, table, row id, type, field and reason of each
   finding. Add `--project N` for one project and `--json` for one JSON
   object per line.

2. Run the dry run, then seal. Sealing needs the vault master key the pod
   already has:

   ```bash
   elitea-main plaintext-credentials seal
   elitea-main plaintext-credentials seal --apply
   ```

   `--apply` moves the values of declared secret fields into the project
   vault, one row per transaction. It is idempotent and resumable: a field
   that already holds a reference is skipped, so you can run it again at any
   time, and after an interruption it continues where it stopped.

3. Fix what `seal` cannot move. Findings with the reason
   `undeclared_credential`, `unknown_type` or
   `declared_credential_not_secret` are left as they are: move each value
   into a secret field or a project secret, and remove the field. The last
   reason is a field the type declares as an ordinary value; check whether
   the type offers a secret field for it.

4. When the report lists no AI provider configuration, set
   `llmGateway.env.ELITEA_GATEWAY_LITERAL_CREDENTIALS: "reject"`. The gateway
   then refuses a provider credential stored in plain text with
   `literal_provider_credential`.

**Rollback.** Set the gateway mode back to `accept`. Sealed rows keep working
on an earlier release: it resolves `{{secret.NAME}}` references the same way.
