package storage

import "time"

// UploadGrantTTL is how long an upload address that this platform gives out
// stays valid: the lifetime of every grant and of every presigned upload URL.
// Every place that gives out such an address uses this one constant.
//
// The background copy to GUID names reads it: bytes that a client sends to an
// address do not pass through any server, so a project counts as equal only when
// a pass has started after the last address that this platform gave out expired.
// The upgrade does not wait for it (see internal/upgrade/stored).
const UploadGrantTTL = 15 * time.Minute
