# Security signals: the no-content proof runs in CI (#2339, ADR-0058)

**What changes.**

- A journey test in the Go test job now proves that a security signal never
  carries a prompt, a tool result or a secret. It plants random markers in
  every input of every registered Main producer and of every signal type,
  and plants hostile strings as a host name and a sign-in login. The
  gateway's producers run in another module: the journey replays the
  gateway wire bodies that the gateway's own tests pin its encoder to,
  byte for byte, and proves what Main stores and exports from them. The
  markers do not pass through the gateway itself. It then exports
  the signals to test OTLP and webhook receivers and searches the signal
  tables, the producers' NATS streams and both receivers' payloads. Any match
  fails the build and names the place.
- A new repository gate, `scripts/ci/check-signal-producer-paths.mjs`, fails
  when a producer path listed in `scripts/ci/signal-producer-paths.json` does
  not start the Go test job. The gateway's signal publisher and guardrail
  verdict producer are listed, so a change to them now also runs the Go
  test job. That run checks Main's handling of the shared wire file; the
  gateway's encoder is held to that file by the gateway's tests.

**Who is affected.** Nobody who runs Elitea. There is no new setting,
migration or metric. The proof found one gap, closed at ingest; see
`2026-12-06-2339-signal-ingest-drops-credentials.md`. Contributors who add a signal
producer register it with the journey
(`services/elitea-main/internal/securitysignal/signaltest/producers.go`),
and for a producer outside elitea-main, they add its paths to
`scripts/ci/signal-producer-paths.json`.

**What to do.** Nothing.
