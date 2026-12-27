---
date: 2026-12-12
---
## Security signals in the admin console: the Overview and the posture card

**A Security signals item in the admin console.** Under **Security**, the new **Security signals** item opens the **Overview**: the open high-severity signals of the last 24 hours, every signal by severity, signals over time by category, and the top projects, agents and sources. Its **Posture** card lists what weakens detection in your setup, each with what to do: inspection off, no prompt-attack detector of medium confidence or above, request kinds that are not inspected, a sink with signals off, a failing or paused sink, no external checkpoint receiver, missing trusted proxy CIDRs, a missing key, a clamped reconcile window, and no dedicated security recipient. For someone who can read the access posture, the card adds the access checks that need attention. While the signal store is off, a banner says so. Security signal notifications now link to the Overview. The Signals, Rules and Export tabs arrive in later releases. See [In the admin console](/console/enterprise-controls/security-signals#in-the-admin-console).
