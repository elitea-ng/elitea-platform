// Package upgrade is the one automatic upgrade to GUIDs (ADR-0068, Amendment 2).
//
// "elitea-migrate upgrade" takes a deployment from any running version straight
// to GUIDs. It converts a copy of each database, never the original, and swaps
// the names when every check passed. Before the swap any failure returns the
// platform to the old state by itself. After the swap the upgrade only goes
// forward.
//
// This package holds what is the same on every platform: the state database,
// the run record, the epoch, the lock, the heartbeat, the phases, the time
// bounds, the return, the resume, the watchdog, the exit codes and the window
// table. Everything that touches the outside is behind an interface of
// interfaces.go (the fence, the database copy, the drain, the conversion, the
// stored objects, the open step), so each part is written and tested alone.
//
// Rules that every part follows:
//
//   - Record, then act. Whatever a step will change is written to the state
//     database before the first change, and a saved value is never overwritten
//     from a live read (Ledger.SaveOnce).
//   - A step can run twice. After a kill the next instance starts the step that
//     the record names again.
//   - A step that cannot change anything after the swap says so in its name.
//   - Nothing is logged that holds a secret or the password of a DSN.
package upgrade
