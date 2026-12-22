# Agentic administration: a new Configuration section, off by default (#3809, ADR-0064)

**What changes.** **Configuration** gains a section, **Agentic Administration**
(`agentic_administration`), the switchboard that the administration endpoint,
the assistant panel and every plan apply of ADR-0064 will read on each call.
Nothing in this release serves agentic administration; the section is the
switchboard that ships first.

- Every setting is off, and the limits are their defaults (plans 30, applies 10
  and reads 600 per hour; 20 pending plans per person and 500 per
  deployment). A section that was never saved, a key that was never saved, a
  value that is not understood and a section that cannot be read all mean off.
- Only a global administrator (`admin.auth.users.super_admin`) sees or saves
  it. The `admin` role does not hold that permission, so an `admin` account no
  longer lists every section of Configuration: this one is missing from its
  list by design. The section is refused under a break-glass elevation and to
  every personal access token.
- Turning a setting on or raising a limit is a `dangerous` change, and turning
  on writes or the client apply of critical plans is `critical`; each one
  raises the `platform.control_disabled` security signal with the change
  `agentic_admin_widened` next to the `config.changed` audit event
  (`config.agentic_administration.changed`).
- A limit above its ceiling (120, 40 and 2,400 per hour; the pending caps can
  only be lowered) is refused on save.

**New environment flag.** `ELITEA_AGENTIC_ADMIN_FORCE_OFF` (Helm value
`main.env.ELITEA_AGENTIC_ADMIN_FORCE_OFF`, empty by default) forces the
surface off whatever the section says. Empty, `false`, `0`, `no` and `off` leave
the section in charge; any other value forces it off.

**Who is affected.** Nobody on upgrade: nothing reads the section yet, and
there is no migration. A receiver of the security signals sees
`agentic_admin_widened` only after an administrator turns a setting on.

**What to do.** Nothing. To make sure a deployment never serves agentic
administration, set the flag above.
