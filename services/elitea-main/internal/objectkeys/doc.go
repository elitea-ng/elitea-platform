// Package objectkeys keeps the project keys of the encryption of private files
// (ADR-0063): one random key per project and version, stored wrapped in
// elitea_storage.project_keys and unwrapped only in the memory of elitea-main.
// The format of the files is libs/go/objcrypt.
//
// Rules:
//
//   - The first write of private content of a project creates version 1. Two
//     replicas can try at once: the database keeps one row, and both read it back.
//   - A key exists only with its project. The foreign key of the table deletes
//     it in the transaction that deletes the project, and refuses a new one after
//     that: such a write gets ErrProjectGone.
//   - A read never creates a key.
//   - Unwrapped keys are in memory only, at most MaxCachedKeys of them and never
//     longer than the TTL after they were read from the database. No key is
//     written to another store, a log, an error or a metric.
//
// The root that wraps the keys is an objcrypt.RootWrapper. RingRoot is the
// default: the vault master key ring. Table registers the rows with the vault key
// rotation (internal/vaultrotation), which moves them to a new ring key; no file
// is touched by it.
//
// Nothing calls this package on a write path yet.
package objectkeys
