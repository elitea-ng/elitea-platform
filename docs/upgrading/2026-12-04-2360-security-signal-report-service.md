# Security signal report service on the platform listener (#2360, ADR-0058)

**What changes.**

- elitea-main's internal platform listener (gRPC over mutual TLS, port 9446)
  serves a new service, `elitea.security.v1.SecuritySignalService/Report`.
  The sub-application host and, later, the scheduler report security signals
  through it; elitea-main stays the only writer of the signal ledger. Only a
  closed list of signal types is accepted (`access.authn_failed`,
  `egress.host_refused`, `sandbox.violation`, `platform.chain_broken`).
- New environment variable `ELITEA_SECURITY_SIGNAL_CLIENTS`: the workload
  identities allowed to report. Empty (the default without DeepWiki or
  Inventory) registers no service.
- New Helm value `main.runtime.securitySignalService.extraClients` (default
  `[]`). The chart renders `ELITEA_SECURITY_SIGNAL_CLIENTS` from the
  sub-application callback identity `dns:elitea-subapp-callback` when
  DeepWiki or Inventory runs, plus this list. `main.env` may not set the
  variable, and an entry that is not a `dns:` or `spiffe://` identity is
  refused at render time, as for the other platform service allowlists.
- New metric `elitea_security_signal_report_refused_total` (label `reason`)
  on elitea-main, and, in the reporting services, the client library's
  `elitea_security_signal_report_dropped_total` (label `reason`).
- The standalone compose file sets `ELITEA_SECURITY_SIGNAL_CLIENTS` to
  `dns:elitea-subapp-callback`.

**Who is affected.** Operators who deploy without the chart or the
standalone compose file and want the sub-application host's signals: set
`ELITEA_SECURITY_SIGNAL_CLIENTS` on elitea-main. No reporter sends signals
yet in this release (the host's and the scheduler's producers follow), so
leaving it empty changes nothing today. No migration, no API contract change.

**What to do.** Nothing with the chart or the standalone compose file. If an
additional workload must report, add its identity to
`main.runtime.securitySignalService.extraClients`.
