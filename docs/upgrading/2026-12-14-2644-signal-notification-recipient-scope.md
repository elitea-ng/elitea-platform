# Security signal notifications follow the recipient's project access (ADR-0058, #2644)

**What changes.**

- A notification route can name users or roles directly. Until now such a
  recipient received every signal the route matched, from any project and
  from the platform partition, on the bell, by e-mail and in the digest.
- The dispatcher now checks each recipient when it delivers a signal. A
  holder of `security.signals.view` still receives every signal the route
  matches. Any other recipient receives a signal only when it belongs to a
  project in which they hold `security.signals.project.view` at that moment,
  and never a platform signal.
- The check uses the same permission resolution as the project signal
  pages, so a role change takes effect at the next delivery pass.
- A queued daily digest is checked again when it is put together: signals
  of a project whose view the recipient has lost since are left out, and a
  digest with nothing left is not sent.
- The hourly "more signals" notice is unchanged.

**What you do.** Review the routes that name users or roles. A named
recipient without `security.signals.view` stops receiving signals of projects
where they do not hold `security.signals.project.view`, and stops receiving
platform signals. Give them the Security auditor role (or another role with
`security.signals.view`) if they should keep receiving every signal, or the
project permission in the projects they should hear about.
