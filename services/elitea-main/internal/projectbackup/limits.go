package projectbackup

import "time"

// The limits of an archive. A limit that is passed is a clear refusal, never a
// silent cut.
const (
	// MaxDefinitionsBytes is the size of definitions.json, read whole.
	MaxDefinitionsBytes = 64 << 20
	// MaxObjects is the number of objects of the definitions.
	MaxObjects = 5000
	// MaxArchiveBytes is the size of an archive on the server and of an upload.
	MaxArchiveBytes = 5 << 30
	// MaxEntries is the number of entries of a zip.
	MaxEntries = 20000
	// MaxEntryBytes is the uncompressed size of one entry other than a file.
	MaxEntryBytes = 1 << 30
	// MaxFileBytes is the size of one package file of a skill.
	MaxFileBytes = 32 << 20
	// MaxTotalUncompressed is the sum of the uncompressed sizes of an archive.
	MaxTotalUncompressed = 16 << 30
	// MaxRatio is the most that an entry may grow when it is unpacked.
	MaxRatio = 200
	// MaxNameBytes is the longest entry name.
	MaxNameBytes = 200
	// MaxScanBytes is the longest text that the scrubber reads. A longer text
	// fails the backup.
	MaxScanBytes = 16 << 20
	// MaxKept is how many archives the server keeps for a project.
	MaxKept = 10
	// KeepFor is how long an archive is kept.
	KeepFor = 7 * 24 * time.Hour
	// MinPassphraseRunes is the shortest passphrase.
	MinPassphraseRunes = 14
	// MaxClashesListed bounds the clashes a preview names.
	MaxClashesListed = 200
	// LeaseFor is how long a job holds its lease between two heartbeats.
	LeaseFor = 2 * time.Minute
	// HeartbeatEvery is how often a worker renews the lease.
	HeartbeatEvery = 30 * time.Second
	// BucketName is the hidden system bucket of the archives.
	BucketName = "project-backups"
)
