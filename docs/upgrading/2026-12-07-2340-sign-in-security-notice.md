# Sign-in pages: a security notice under the form (#2340, ADR-0058)

**What changes.**

- Both sign-in pages that Elitea serves (the password page `/auth/form/login`
  and the single sign-on page `/auth/login`) now show one sentence under the
  form, by default: "Security events on this system are recorded and may be
  reported to your organisation's security team."
- The sentence is the new key `disclosure_text` of the **Security Signals**
  configuration section (`security_signals`). Plain text, at most 500
  characters, one paragraph, no markup. Empty shows no notice. Each save is a
  `config.changed` security audit event that names the key. A saved change
  shows within 15 seconds; if the store cannot be read, the pages show the
  default sentence.
- No migration, no chart value and no API contract change.

**Who is affected.** Every deployment: every person who signs in sees the
sentence from the first page load after the upgrade.

**What to do.** Ask your legal function to review the wording before you
upgrade. To change it or remove it, save `disclosure_text` on the admin
**Configuration** page, section **Security Signals**. See
[Data protection](../../apps/elitea-docs/src/content/docs/admin/enterprise-controls/data-protection.mdx#the-sign-in-security-notice).
