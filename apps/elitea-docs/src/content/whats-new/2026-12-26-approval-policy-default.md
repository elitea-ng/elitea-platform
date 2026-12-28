---
date: 2026-12-26
---
## The approval policy applies without a save

The default approval policy is now on from the start. Before, it applied only after an administrator saved **Agent rules > Approval Policy** once. Now an agent of the `high` or `critical` risk tier asks a person before each `delete`, `external_send` and `payment` call, and an agent of the `low` or `medium` tier asks for nothing new. This includes runs that nobody watches: a schedule, a webhook or a pipeline can now wait for an approval or end. A saved section still wins, and a tier that you saved with an empty list stays empty. To keep the old behaviour, save every tier with an empty list. See [Tool categories and approval policy](/console/enterprise-controls/runtime-safety#tool-categories-and-approval-policy).
