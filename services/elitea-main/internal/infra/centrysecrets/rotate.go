package centrysecrets

import (
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

// RewrapWithRing re-wraps one stored project key under the ring's active key
// id (issue 2957). The project key itself does not change, so the data row is
// not touched. The wrapped bytes keep the form they had (the 44-character
// encoding, or the 32 raw bytes an early build wrote), so every reader that
// opened the row opens it again. When encryptedVault is not nil the project
// key must open it first: a row whose key does not open its data is refused,
// never re-wrapped (ErrInvalidProjectKey).
func RewrapWithRing(ring *vaultkey.Ring, rowKeyID *string, storedProjectKey, encryptedVault []byte) ([]byte, error) {
	inner, projectKey, err := unwrapStored(ring, rowKeyID, storedProjectKey)
	if err != nil {
		return nil, err
	}
	defer clearBytes(inner)
	defer clearKey(&projectKey)
	if encryptedVault != nil {
		plaintext, ok := decryptFernet(projectKey, encryptedVault)
		if !ok {
			return nil, ErrInvalidProjectKey
		}
		clearBytes(plaintext)
	}
	return wrapUnderActive(ring, inner)
}

// RekeyWithRing gives a project a NEW project key (issue 2957, the
// --rekey-projects mode): it opens encryptedVault with the stored key,
// re-encrypts the same plaintext bytes under a fresh random key, and wraps
// that key under the ring's active key id. The old project key no longer
// opens anything the caller writes back. encryptedVault nil (a key row with
// no data row) re-keys the key row alone.
func RekeyWithRing(ring *vaultkey.Ring, rowKeyID *string, storedProjectKey, encryptedVault []byte) (newStoredKey, newVault []byte, err error) {
	inner, oldKey, err := unwrapStored(ring, rowKeyID, storedProjectKey)
	if err != nil {
		return nil, nil, err
	}
	clearBytes(inner)
	defer clearKey(&oldKey)

	var fresh [fernetKeyBytes]byte
	if _, err := rand.Read(fresh[:]); err != nil {
		return nil, nil, ErrInvalidProjectKey
	}
	defer clearKey(&fresh)
	if encryptedVault != nil {
		plaintext, ok := decryptFernet(oldKey, encryptedVault)
		if !ok {
			return nil, nil, ErrInvalidProjectKey
		}
		newVault, err = encryptFernet(fresh, plaintext, time.Now().UTC(), rand.Reader)
		clearBytes(plaintext)
		if err != nil {
			return nil, nil, err
		}
	}
	encoded := []byte(base64.URLEncoding.EncodeToString(fresh[:]))
	defer clearBytes(encoded)
	newStoredKey, err = wrapUnderActive(ring, encoded)
	if err != nil {
		clearBytes(newVault)
		return nil, nil, err
	}
	return newStoredKey, newVault, nil
}

// unwrapStored opens a wrapped key row under its kid and returns the bytes it
// held (inner) and the decoded project key.
func unwrapStored(ring *vaultkey.Ring, rowKeyID *string, stored []byte) ([]byte, [fernetKeyBytes]byte, error) {
	var projectKey [fernetKeyBytes]byte
	if ring == nil {
		return nil, projectKey, ErrInvalidMasterKey
	}
	master, err := ring.Key(vaultkey.RowKeyID(rowKeyID))
	if err != nil {
		return nil, projectKey, err
	}
	decodedMaster, ok := decodeFernetKey(master)
	clearBytes(master)
	if !ok {
		return nil, projectKey, ErrInvalidMasterKey
	}
	inner, ok := decryptFernet(decodedMaster, stored)
	if !ok {
		return nil, projectKey, ErrInvalidProjectKey
	}
	switch len(inner) {
	case fernetKeyBytes:
		copy(projectKey[:], inner)
	default:
		projectKey, ok = decodeFernetKey(inner)
		if !ok {
			clearBytes(inner)
			return nil, projectKey, ErrInvalidProjectKey
		}
	}
	return inner, projectKey, nil
}

func wrapUnderActive(ring *vaultkey.Ring, inner []byte) ([]byte, error) {
	master, err := ring.Key(ring.Active())
	if err != nil {
		return nil, err
	}
	decodedMaster, ok := decodeFernetKey(master)
	clearBytes(master)
	if !ok {
		return nil, ErrInvalidMasterKey
	}
	defer clearKey(&decodedMaster)
	return encryptFernet(decodedMaster, inner, time.Now().UTC(), rand.Reader)
}
