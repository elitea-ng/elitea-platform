---
date: 2026-11-29
---
## Long threads in the desktop app stay responsive

A desktop thread that ran for hours could slow the app down until the window went blank or showed the desktop through it.

- The thread now shows the newest steps of each turn and the newest turns. **Show earlier steps** and **Show earlier turns** bring back the rest. Scroll back to the end and they are put away again.
- The local session store no longer keeps a copy of every model request inside each reply. The copies made a long thread's session grow into gigabytes, slowed the start of each turn, and could make the agent forget earlier turns. After the update the app removes the copies already stored and gives the freed disk space back by itself, in the background. If more than 256 MB would remain, run the shrink that **Troubleshoot** offers instead.
- A long turn no longer ends with "the platform refused the sign-in" when its token expires while the platform cannot be reached: the call is retried. A token the model gateway refuses is renewed once.
