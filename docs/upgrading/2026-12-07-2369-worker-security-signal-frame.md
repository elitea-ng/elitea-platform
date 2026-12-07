# Worker security signal frame on the output plane (#2369, ADR-0058)

**What changes.**

- The runtime output protocol gains an event type,
  `EXECUTION_OUTPUT_EVENT_TYPE_V1_SECURITY_SIGNAL` (9), and a payload,
  `SecuritySignalV1` (oneof field 34 of `ExecutionOutputFrameV1`). Both are
  additive and wire-compatible.
- The main service accepts such a frame on the existing output listener
  (port 9446, mutual TLS) from the Worker identity that held the lease it
  names, also after that lease ended, and stores it in the security signal
  ledger (attribution `stale_lease` after the lease ended). A frame that
  names a lease never issued to that Worker is refused with
  `PROTOCOL_VIOLATION` and nothing is written.
- No migration, no new setting, no new port and no new NATS permission.

**Who is affected.** Operators who upgrade the main service and the Workers
separately. No Worker of this release sends the frame yet (the Worker side
is #2659).

**What to do.**

- Roll the main service out before Workers that send the frame. A main
  service of an earlier release does not know the event type and refuses
  the frame as malformed, which ends that Worker's output stream.
- Nothing else.
