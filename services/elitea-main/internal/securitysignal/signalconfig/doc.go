// Package signalconfig is the security signal configuration (ADR-0058
// decision 8, story E0.10a, issue 2337): the `security_signals` platform
// section, the severity override rules, the per-replica override cache that
// ingest reads, and the project override store
// (elitea_runtime.security_signal_project_settings).
//
// It is its own package, not part of platformconfig or repos, because it
// imports package securitysignal, and those two are reachable from the
// internal gRPC listeners: securitysignal holds producers that name the
// administration permission mode, which no internal handler may reach
// (internal/transport TestInternalHandlersNeverResolveTheAdministrationMode).
// Only the composition root (cmd/elitea-main) and the admin Configuration
// section import it.
package signalconfig
