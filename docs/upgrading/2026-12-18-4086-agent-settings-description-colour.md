# Agent settings section descriptions read role.textMuted (#4086, ADR-0062)

**What changed.** The agent editor's settings sections (Memory, Heartbeat, Workforce, Run caps) now use the shared
`FormSection` (`shared/ui/form-section`). The line of explanation under each section's heading reads `role.textMuted`.
Before, it had no colour of its own and took the page's text colour, `text.primary`.
At the default pack the two colours are the same, so nothing changes there.

**Which ids read what.** The four descriptions read `role.textMuted`. `text.primary` still paints the screens that read it.

**Who is affected.** A deployment that states `role.textMuted` with a colour other than its `text.primary`: these four
lines change to the `role.textMuted` colour.
A deployment that tunes `text.primary` and does not state `role.textMuted` is not affected, because `role.textMuted`
takes a tuned `text.primary` when `role.textMuted` is not stated (`legacy-roles.json`).
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the muted text role on these lines. To keep the old colour, state `role.textMuted`
with the colour of `text.primary`; it also changes the other screens that read `role.textMuted`.
