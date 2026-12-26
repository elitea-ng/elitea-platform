package migrate

import "crypto/subtle"

// CanonicalRow turns a row of the ledger into the form the binary writes today.
// A row is the current text of its migration, or the released text of a migration
// that was rewritten after release (releasedTexts); both are the same migration.
// ok is false for any other row: a version the binary does not know, another
// name, or a checksum that is neither. That is drift, and it is never accepted.
func CanonicalRow(manifest []Migration) func(version int64, name string, checksum []byte) (canonicalName string, canonicalChecksum []byte, ok bool) {
	byVersion := make(map[int64]Migration, len(manifest))
	for _, migration := range manifest {
		byVersion[migration.Version] = migration
	}
	return func(version int64, name string, checksum []byte) (string, []byte, bool) {
		migration, known := byVersion[version]
		if !known {
			return "", nil, false
		}
		current := migration.Checksum[:]
		if releasedText(migration, checksum) {
			return migration.Name, current, true
		}
		if name == migration.Name && len(checksum) == len(current) && subtle.ConstantTimeCompare(checksum, current) == 1 {
			return migration.Name, current, true
		}
		return "", nil, false
	}
}
