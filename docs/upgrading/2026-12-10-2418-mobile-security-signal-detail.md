# Mobile app: a security signal notification opens a read-only signal screen (#2418, ADR-0058 E5.16)

**What changes.** In the mobile app a `security_signal` notification now shows
its severity and the server's sentence, and a tap opens a read-only signal
screen. So does the link `elitea://security/signals/<id>?scope=central` (or
`?scope=project&project=<id>`). The screen reads `getSecuritySignal` for a
central scope and `getProjectSecuritySignal` for a project scope (client
contract 1.87; both operations were already in the generated client). It shows
the signal's type, severity, confidence, category, time, project or
"Platform", and the actor-role and provenance labels, and offers no edit,
triage or rule control.

**Who is affected.** Deployments that route security signal notifications to
people who use the mobile app. Nothing changes on the server, in the
contract, in the database or in configuration.

**What to do.** Nothing. A recipient who no longer holds the permission the
link was sent for, or whose signal was deleted, sees "This signal is not
available". A workspace older than client contract 1.87 shows that the app
cannot show signals yet.
