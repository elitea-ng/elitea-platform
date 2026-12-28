# The loading ring of a button follows its label (#3116, ADR-0062)

**What changed.** The loading ring inside a button (`Button`, `BaseBtn`) takes the colour of the button's label
(`currentColor`) in place of `role.primary`. `role.primary` is the fill of a primary button, so the ring could not be
seen on that fill, and on a dark page it read 2.2–2.7 to 1.

**Who is affected.** A deployment that states `role.primary` sees no change in the ring now: the ring follows the label
of each button variant, its disabled state included. Rings outside a button (`IconButton`, `ButtonBase`, a ring on its
own) do not read this rule and stay as they were.

**What to do.** Nothing. A call site that wants another colour for its ring passes `color` to `CircularProgress`.
