# Template value limits in State modifier, Router and agent instructions (#2967)

**What changed.**

- One render of a template creates at most about 16 MB of data in total
  (a fuel budget of 250,000 units at 64 bytes per unit), and its work is
  bounded. A value that would exceed the budget (repetition, concatenation,
  `join`, `replace`) is refused before it is allocated. The node fails with
  "the template exceeds its size or work limit".
- The same limits apply to State modifier templates, Router conditions and
  agent instructions.
- The template engine no longer has `debug()`.
- Gateway routing CEL rules have a cost limit. Main refuses a rule whose
  cheapest evaluation is over it when the rule is saved, and the gateway
  refuses it when compiling.

**What you do.**

- Templates that built very large strings now fail. Find them in failed runs
  by the message above, and move the large values out of the template (for
  example into an artifact or a Code node).
- Remove `debug()` from templates.
- Check your saved gateway routing rules after the upgrade. A stored rule over
  the CEL cost limit is rejected when the gateway loads it, and the traffic it
  routed falls through to the next rule or the default target. Save it again in
  a simpler form; Main tells you when a rule is over the limit.
