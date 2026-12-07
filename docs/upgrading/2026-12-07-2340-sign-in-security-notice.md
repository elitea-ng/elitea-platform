# Sign-in pages: a security notice under the form (#2340, ADR-0058)

**What changes.**

- Both sign-in pages that Elitea serves (the password page `/auth/form/login`
  and the single sign-on page `/auth/login`) now show one sentence under the
  form, by default: "Security events on this system are recorded and may be
  reported to your organisation's security team."
- The sentence is the new key `disclosure_text` of the **Security Signals**
  configuration section (`security_signals`). Plain text, at most 500
  characters, one paragraph, no markup or invisible formatting characters.
  Empty shows no notice. Each save is a `config.changed` security audit event
  that names the key. A saved change shows within 15 seconds; if the store
  cannot be read, the pages keep the text they last read, and show the default
  sentence before any successful read.
- No migration, no chart value and no API contract change.

**Who is affected.** Every deployment: every person who signs in on an Elitea
sign-in page sees the sentence from the first page load after the upgrade. A
deployment with exactly one single sign-on provider and no password sign-in
redirects straight to the provider and shows no Elitea sign-in page, so it
shows no notice: put the sentence on the identity provider's sign-in page.

**What to do.** Ask your legal function to review the wording before you
upgrade. To change it or remove it, save `disclosure_text` on the admin
**Configuration** page, section **Security Signals**. See
[Data protection](../../apps/elitea-docs/src/content/docs/admin/enterprise-controls/data-protection.mdx#the-sign-in-security-notice).
