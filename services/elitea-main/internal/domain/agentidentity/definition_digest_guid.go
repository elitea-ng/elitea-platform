package agentidentity

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/google/uuid"
)

// VersionDefinitionDigestGUID is the digest of a root application version's
// definition after the switch to GUIDs (ADR-0068). It has the shape of
// VersionDefinitionDigest, with the three numbers replaced by the 16 bytes of
// the project, agent and version GUIDs, and its own domain, so a digest of one
// form can never be read as the other: SHA-256 over
// "elitea.runtime.application-definition.v2\x00", the three GUIDs, the
// big-endian length of the definition and the definition bytes.
//
// The switch command computes it again for the bindings and releases whose
// digest was valid before the switch (internal/guidswitch).
func VersionDefinitionDigestGUID(projectID, applicationID, versionID uuid.UUID, definition []byte) ([32]byte, error) {
	var digest [32]byte
	if projectID == uuid.Nil || applicationID == uuid.Nil || versionID == uuid.Nil || len(definition) == 0 {
		return digest, ErrDefinitionUnreadable
	}
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(definition)))
	hash := sha256.New()
	_, _ = hash.Write([]byte("elitea.runtime.application-definition.v2\x00"))
	_, _ = hash.Write(projectID[:])
	_, _ = hash.Write(applicationID[:])
	_, _ = hash.Write(versionID[:])
	_, _ = hash.Write(length[:])
	_, _ = hash.Write(definition)
	hash.Sum(digest[:0])
	return digest, nil
}
