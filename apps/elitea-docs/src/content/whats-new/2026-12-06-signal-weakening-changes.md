---
date: 2026-12-06
---
## Every change that weakens security signals raises a signal

Switching a security signal category off, widening the coalescing window, lowering a severity (also by removing or lowering a project override) and shortening the retention of signals or of the gateway request log now each raise `platform.control_disabled` with the kind of change, in the same transaction as the change. The two Security Signals keys `enabled_categories` and `coalescing_window_seconds` are now in force. Floor types (the `platform.*` types and the break-glass types) are always recorded, whatever the categories, and always pass an export filter. See [Detection-weakening changes and floor types](/console/enterprise-controls/audit-evidence-and-retention#detection-weakening-changes-and-floor-types).
