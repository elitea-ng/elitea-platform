package agentidentity

import (
	"crypto/sha256"
	"encoding/binary"
)

// LegacyVersionDefinitionDigest is the digest of a version's definition in the
// form that held the project, agent and version as numbers: SHA-256 over
// "elitea.runtime.application-definition.v1\x00", three 64-bit big-endian
// numbers, the definition's length as 64-bit big endian, then the definition
// bytes. Only the switch command (internal/guidswitch) calls it, to find out
// whether a stored digest was valid before the ids became GUIDs. Nothing that
// serves a request may call it.
func LegacyVersionDefinitionDigest(project, application, version int64, definition []byte) ([32]byte, error) {
	var digest [32]byte
	if project <= 0 || application <= 0 || version <= 0 || len(definition) == 0 {
		return digest, ErrDefinitionUnreadable
	}
	var frame [32]byte
	binary.BigEndian.PutUint64(frame[0:8], uint64(project))
	binary.BigEndian.PutUint64(frame[8:16], uint64(application))
	binary.BigEndian.PutUint64(frame[16:24], uint64(version))
	binary.BigEndian.PutUint64(frame[24:32], uint64(len(definition)))
	hash := sha256.New()
	_, _ = hash.Write([]byte("elitea.runtime.application-definition.v1\x00"))
	_, _ = hash.Write(frame[:])
	_, _ = hash.Write(definition)
	hash.Sum(digest[:0])
	return digest, nil
}
