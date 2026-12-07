# Gateway output detector for URLs that carry data; taxonomy 1.12.0; client contract 1.86 (#2383, ADR-0058)

**What changes.**

- The LLM gateway has a new guardrail detector type, `exfil_url`, for output
  entries only. It finds `http` and `https` URLs in an answer that carry data
  (a query string or user information) to a host outside the entry's
  `allowed_hosts` (at most 64 entries: an exact host, a host with a port, or
  `*.domain`; no CIDR block). The admin API refuses the type on an input
  entry and in the prompt-injection slot.
- A verdict of the detector becomes a `content.exfil_url` security signal
  with the detector class `exfil-url` (`medium` confidence). The signal
  taxonomy moves to 1.12.0: the class is declared, and `content.exfil_url`
  accepts the dispositions `warned` and `masked` (both `medium`) besides
  `flagged` and `blocked`.
- The run view's verdict `detector_type` enum gains `exfil_url` (client
  contract 1.86). A client that parses verdicts must accept the new value.
- No migration, no new setting, no chart value. No entry uses the detector
  until an administrator adds it.

**What to do.**

- Roll out elitea-main before or with the gateway. An elitea-main of an
  earlier release refuses an entry with `exfil_url` on write, and refuses
  the masked and warned `content.exfil_url` signals the gateway publishes;
  the gateway of an earlier release does not load an entry with the type.
- Nothing else.

**Rollback.** Remove or disable the entries that use `exfil_url` first, then
roll back the gateway and elitea-main images. An entry with the type stays
in the database and an earlier gateway skips it as an entry it cannot load.
