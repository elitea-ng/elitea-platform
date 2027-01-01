---
date: 2026-12-31
---
## Many people can sign in at the same time

When many people sign in within a minute from one address, the ones past the limit now see a page that says so and tries again by itself, instead of an error. They get in without starting again. An operator can raise the limit of 120 sign-in starts per minute and address, up to 6000, with `ELITEA_SSO_ATTEMPTS_PER_MINUTE`, and the metric `elitea_auth_signin_throttled_total` counts the refusals.

A new personal project is now made in about a third of a second, however many projects the installation has, so the first sign-ins of a large company are quick. Nothing needs to be done: the upgrade records the recipe by itself. See "Many people signing in at once" in the scaling guide.
