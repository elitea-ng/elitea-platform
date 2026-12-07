# The worker reports security signals to elitea-main (#2659, ADR-0058)

**What changes.**

- The agent worker gains the publishing side of security signals: each run
  has a signal sink that its tool policy and egress ledger reach, and a
  publisher that sends each signal as a frame on the output plane the worker
  already uses (gRPC over mutual TLS to elitea-main). The frame carries only
  fixed labels and bounded fields (the signal type, the decision, a host and
  port, a tool name); never a prompt, a tool argument or a URL. The controls
  that raise the signals arrive in later releases; this one sends none yet.
- Signals are queued per run in memory (256 per run) and sent off the run's
  path: a full queue drops the newest signal and counts it, and the next
  frame carries the count. A worker that crashes loses its queued signals.
  At the end of a run the worker waits up to 2 seconds to send what is left.

**Who is affected.** Nobody needs to act. elitea-main accepts the frame since
#2369.

**What to do.** Roll out elitea-main first (any release with #2369), then
the workers: an older elitea-main refuses the frame, and the worker counts
the refusal and drops the signal without affecting the run. There is no new
setting.
