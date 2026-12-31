// Package objectkeys keeps the project keys of the encryption of private files
// (ADR-0063): one random key per project and version, stored wrapped in
// elitea_storage.project_keys and unwrapped only in the memory of elitea-main.
// The format of the files is libs/go/objcrypt.
//
// Rules:
//
//   - The first write of private content of a project creates version 1. Two
//     replicas can try at once: the database keeps one row, and both read it back.
//   - A key is made only for a project that exists, and is readable only while
//     the project row exists: such a write or read gets ErrProjectGone after the
//     delete. The key itself is destroyed by the last step of the project delete
//     (Shredder), after the files of the project are removed, and only while no
//     project has the id.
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
