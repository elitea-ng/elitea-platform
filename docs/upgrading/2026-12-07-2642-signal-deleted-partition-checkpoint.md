# Security signals: a final checkpoint before a deleted project's partition goes (#2642, ADR-0058)

**What changed.** When a project is deleted, each enabled export sink that
was sent signals of its partition now receives one last signed
`chain.checkpoint` of that partition, with `chain_status` `deleted`, before
any of its rows are removed. elitea-scheduler holds the partition until every
such sink has that checkpoint, or the sink record is deleted, for the
existing export grace (`main.auditExport.expiryGrace`, 72 hours by default)
at most. Past the grace it deletes the partition anyway and counts it in the
new counter `elitea_security_signal_partition_delete_unconfirmed_total` on
its metrics port.

**Who is affected.** Installs that export security signals and delete
projects. A project's signals may now stay up to the grace longer while a
receiver is down. No migration, no setting, no route changes.

**What to do.** Nothing. Accept `chain_status` `deleted` on a checkpoint as
the end of that partition's chain. To alert on unconfirmed deletions,
alert on any increase of the new counter.
