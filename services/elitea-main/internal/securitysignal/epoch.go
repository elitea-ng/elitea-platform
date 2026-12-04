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
// Main is the only writer of the ledger. An append rotates a due epoch, and
// the idle rotator (epoch_idle.go, E0.7b, issue 2332) rotates a due epoch
// that holds a signal but gets no new write, so retention can delete an
// idle partition's signals too. Each rotation writes the signed epoch link
// (epoch_link.go) as partition_seq 1 of the new epoch, in the transaction
// that moves the head. Epochs written before E0.7b start with a signal row.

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
