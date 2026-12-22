# Administration: a dangerous action without a reason answers 400 `reason_required` (#2554, ADR-0059 R4.8)

**BREAKING CHANGE, major release.** The warning period of ADR-0059 decision 6 ends on the sunset date, brought forward to **2026-12-20** by ADR-0059 amendment 2026-12-20. Part of the one removal pull request with #2548 and #2553.

**What changed.** A request to a dangerous administration action (an entry of the action table that asks for a reason) without a reason is refused with `400 reason_required` and does nothing. Until now it was served, answered the header `Elitea-Reason-Missing: 1` and was audited as `reason_missing`. The header is no longer sent and new audit rows no longer set `reason_missing` (old rows keep it). A malformed reason is still `400 reason_invalid`.

**Who is affected.** Scripts and automation that call a dangerous administration route over HTTP without a reason. The console and the web client already send one.

**What to do BEFORE upgrading.** Send the reason with every such request: the headers `Elitea-Reason-Code` (one of `incident`, `request`, `maintenance`, `correction`, `offboarding`, `other`) and `Elitea-Reason` (percent-encoded UTF-8, at most 500 bytes; required text for `other`), or, for a request with a body, the fields `reason_code` and `reason`. Look for `Elitea-Reason-Missing` in your response logs: any request that got it fails after the upgrade.

**Rollback.** The previous release serves the request again without a reason.
