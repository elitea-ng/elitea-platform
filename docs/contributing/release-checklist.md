# Release checklist

Steps a person does before a platform release is tagged. CI does not check
them. Each item names the change that added it. Tick each one in the release
pull request or the release issue.

## Before the first release that includes a change

- [ ] **Counsel review of the security notice and the data protection page**
  (ADR-0058 E0.13, #2340). The firm's counsel reviews the wording of the
  sign-in security notice (the default of `disclosure_text`,
  `services/elitea-main/internal/platformconfig/securitysignals.go`) and the
  page `apps/elitea-docs/src/content/docs/console/enterprise-controls/data-protection.mdx`
  before the first release that ships them. Record who reviewed it and when.
