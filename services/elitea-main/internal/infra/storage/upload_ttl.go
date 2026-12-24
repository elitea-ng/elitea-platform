package storage

import "time"

// UploadGrantTTL is how long an upload address that this platform gives out
// stays valid: the lifetime of every grant and of every presigned upload URL.
// Every place that gives out such an address uses this one constant.
//
// The upgrade to GUIDs reads it: bytes that a client sends to an address do not
// pass through any server, so the upgrade starts its last pass over the stored
// objects only after the last address that an old server gave out has expired.
const UploadGrantTTL = 15 * time.Minute
