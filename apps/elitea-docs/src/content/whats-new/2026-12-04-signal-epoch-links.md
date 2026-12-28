---
date: 2026-12-04
---
## Security signal epochs open with a signed link, and idle epochs close

Each new epoch of the security signal ledger now starts with a link signed by the epoch link key. The link records the last hash and length of the epoch before it. A later epoch therefore still verifies after retention deleted the earlier ones, a forged or missing link is reported, and a removed or rewritten row at the end of a closed epoch is found. Elitea also closes an idle partition's open epoch once it is a week (platform) or a month (project) old, so the retention maximum now holds for projects that stop raising signals. With the signing key missing, epochs still rotate and their links are marked unsigned. See [Signal chain epochs](/console/enterprise-controls/audit-evidence-and-retention#signal-chain-epochs).
