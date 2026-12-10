# Security signal for a refused DeepWiki clone (#2375)

**What changes.** When the sub-application host has its signal reporter
(`ELITEA_DEEPWIKI_ARTIFACT_SERVICE_URL` set, as the chart does), each clone
the DeepWiki runner refuses because its Git host is not on
`ELITEA_DEEPWIKI_GIT_ALLOWLIST` (or because the allowlist is empty) is
reported to elitea-main as one `egress.host_refused` (disposition `blocked`,
severity medium). The signal has the labels `reason:host-not-allowed` (or
`reason:bad-target` for a host that cannot be read), `engine:DeepWiki`,
`host:<the Git host>` when it is a plain host name, and
`execution:<run id>` when the call carries a verified one. It lands in the
partition of the project of the call's verified identity, or in the platform
partition when the host has no identity secret. It never holds the repository URL,
its path or credentials, or the allowlist entries. The report uses the
existing mutual-TLS callback connection to elitea-main's
`SecuritySignalService`; there is no new connection or port.

**Who is affected.** Nobody has to act. There is no migration and no new
setting. The clone refusal and its error text are unchanged, and a slow or
unreachable elitea-main never delays it: the report is dropped and counted.

**What to check.** The sub-application host image now also contains
`libs/go/egresslib`. If you build images yourself from the repository, use
the updated `services/elitea-subapp-host/Containerfile`.
