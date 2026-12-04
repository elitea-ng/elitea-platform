package securitysignal

// Epoch rotation of the ledger chain (ADR-0058 decision 4 "Ledger", story
// E0.7a2, issue 2631).
//
// Each chain partition is cut into epochs, and each epoch is its own chain
// from partition_seq 1. Retention (the elitea-scheduler epoch sweeper)
// deletes whole closed epochs, so a later epoch still verifies after an
// earlier one is pruned. An epoch's age runs from its FIRST row's
// recorded_at: once that is a week old (the platform partition) or a
// calendar month old (a project partition), the next append moves the head
// to an empty next epoch and writes its row there as partition_seq 1.
//
// Rotation happens only on write, because Main is the only writer of the
// ledger. A partition with no new signal therefore keeps its open epoch past
// the retention maximum until its next write; idle rotation comes with the
// signed epoch link (E0.7b, issue 2332), which also writes the link row as
// the first row of the new epoch. Until E0.7b the first row of every epoch
// has a zero prev_hash.

import "time"

// PlatformEpochLength is the epoch length of the platform partition: a week,
// so a legal hold there keeps at most a week of other people's signals.
const PlatformEpochLength = 7 * 24 * time.Hour

// ProjectEpochMonths is the epoch length of a project partition in calendar
// months (UTC).
const ProjectEpochMonths = 1

// EpochBoundary is the instant an epoch of partition that started at start
// closes: start plus a week for the platform partition, start plus one
// calendar month (UTC, time.AddDate normalisation) for a project partition.
func EpochBoundary(partition string, start time.Time) time.Time {
	start = start.UTC()
	if partition == PlatformPartition {
		return start.Add(PlatformEpochLength)
	}
	return start.AddDate(0, ProjectEpochMonths, 0)
}

// EpochRotationDue reports whether an append at now must open a new epoch
// after an epoch of partition whose first row was recorded at start. A write
// before the boundary stays in the epoch; a write at or after it rotates.
func EpochRotationDue(partition string, start, now time.Time) bool {
	if start.IsZero() {
		return false
	}
	return !now.Before(EpochBoundary(partition, start))
}
