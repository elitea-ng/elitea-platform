# The first stable release with both replacements is v7.11.0 (#3199, ADR-0059)

**What changed.** The sunset note of 2026-12-02 (#2579) could not name a
release, because no stable release held both replacements of the legacy
administration items yet. Now one does: **v7.11.0** is the stable release that
shipped both, the sealed break-glass sign-in (R2.7c) and the reason handling of
dangerous actions (R3.8b). It is recorded as `REPLACEMENT_RELEASE` in
`scripts/ci/check-sunset.mjs`, and the sunset check verifies that the tag is
stable and holds both merges.

**Who is affected.** Nobody; nothing changes in a running deployment. This note
records a fact for planning. The removal of the legacy items (#2548, #2553,
#2554) is not part of this change.

**What to do.** Nothing. If you still use the legacy permission names
`runtime.plugins` and `configuration.governance`, an `inherit` administration
access on a token, or send dangerous actions without a reason, the replacements
are available from v7.11.0. The Access posture page lists what still depends on
the legacy items.
