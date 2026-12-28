package storage

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The final zero byte separates this identity from other SHA-256 uses.
// See libs/proto/elitea/runtime/v1/runtime_application_version_v1.md.
//
// Version 2 (ADR-0068): the three ids are GUIDs, written as their 16 raw bytes.
// It is the framing of executionchildscope.FrozenDefinitionDigest and of the
// digests the switch command computes again.
const runtimeApplicationDefinitionDigestDomain = "elitea.runtime.application-definition.v2\x00"

// runtimeApplicationDefinitionSHA256 identifies exact pre-redemption bytes.
// The caller supplies only claim-authorized and resolved identities.
// Materialized credentials and caller-selected digest fields are not inputs.
func runtimeApplicationDefinitionSHA256(
	projectID objectids.ProjectID,
	applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
	frozen json.RawMessage,
) (string, error) {
	if !projectID.Valid() || !applicationID.Valid() || !versionID.Valid() ||
		len(frozen) == 0 || len(frozen) > maxRuntimeApplicationVersionResponseBytes {
		return "", errors.New("frozen application definition is invalid")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(frozen, &object) != nil || len(object) == 0 {
		return "", errors.New("frozen application definition is invalid")
	}
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(frozen)))
	digest := sha256.New()
	// hash.Hash.Write always returns a nil error.
	_, _ = digest.Write([]byte(runtimeApplicationDefinitionDigestDomain))
	_, _ = digest.Write(projectID[:])
	_, _ = digest.Write(applicationID[:])
	_, _ = digest.Write(versionID[:])
	_, _ = digest.Write(length[:])
	_, _ = digest.Write(frozen)
	return hex.EncodeToString(digest.Sum(nil)), nil
}
