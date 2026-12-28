---
date: 2026-12-13
---
## Security signals: the Export tab

**See whether your SIEM gets its events.** The admin console's **Security › Security signals** item has an **Export** tab. It lists every operator and administrator export sink with its status (delivering, failing, paused or not delivering), identity mode, last delivery, dead letters and last error. It shows a banner on a sink that receives no security signals until its switch is turned on, and offers **Send test event**, which shows the receiver's answer. A sink paused because the receiver refuses its credential shows when and why it paused, and offers **Re-drive dead letters**. Reading the sinks needs `security.export.manage`. See [Export](/console/enterprise-controls/security-signals#export).
