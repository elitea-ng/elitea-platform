---
date: 2026-12-04
---
## Security signals are deleted after 400 days, by whole epochs

The security signal ledger now has a retention sweep. Each partition is cut into epochs, a week for the platform and a month per project. Once an epoch is closed and its newest signal is older than the maximum, the whole epoch is deleted. The **Security signals** class on the Data retention page defaults to 400 days and accepts 30 to 36500 days, or keep forever. The open epoch is never deleted. A legal hold does not pin signal epochs yet. See [Epochs and retention of the ledger](/console/enterprise-controls/audit-evidence-and-retention#epochs-and-retention-of-the-ledger).
