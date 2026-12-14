# Re-identify a pseudonym with a stated reason (#2431)

**What changes.**

- New route `POST /api/v2/admin/security_signals/administration/reidentify`
  (operation `reidentifySecuritySignalSubject`). It resolves the actor, the
  affected person or the author of a security signal to the person behind
  the surrogate, with a reason code. It needs `security.signals.reidentify`,
  which no built-in role holds, and it is refused under a break-glass
  elevation.
- `AccessReasonCode` gains `legal_hold`. Only this route accepts it, with a
  `hold_id`; the evidence reference routes refuse it with HTTP 400.
- A person pending erasure resolves only with `legal_hold` and an active
  `user` hold that names them. An erased person resolves to nobody.
- Each attempt, a 404 miss included, writes one
  `ai.elitea.security.v1.subject.reidentified`
  security audit event (action `security.signals.reidentify.resolve`), with
  codes only. A sink with the `security_audit` source receives it. An
  attempt that cannot be recorded answers HTTP 503.
- The answer carries `Cache-Control: no-store`.
- The admin console shows **Resolve** in the signal drawer to holders of the
  permission.
- The client contract moves to 1.124. The change only adds to it.

**What you do.** Nothing, unless people in your organisation must resolve
pseudonyms. In that case a `super_admin` adds `security.signals.reidentify` to
a custom administration role and assigns that role to those people.
