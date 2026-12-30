---
date: 2026-12-29
---
## The upgrade recognises the public project by its listings

The upgrade to 10 checks that `ELITEA_AI_PROJECT_ID` names the project that holds the Marketplace listings. It now recognises a listed agent or skill by the project and agent it was published from, so another project with many agents no longer stops the upgrade. The check also runs before the platform stops.

The upgrade also removes the run records that belong to deleted agents in the right order. It also accepts records of actions that the platform itself or a deleted person took. An installation with such records no longer goes back to the old version in the middle of the upgrade.
