package centrysecrets

import (
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

// OpenWithRing opens a vault whose project key row carries rowKeyID (nil or
// empty: vaultkey.LegacyKeyID, every row stored before the key ring). With a
// nil ring the key row is the unwrapped key, as OpenUnwrapped reads it.
//
// A row whose kid the ring does not hold fails with a
// *vaultkey.UnknownKeyIDError naming the kid, never with ErrInvalidMasterKey:
// the operator's fix is to put that key back in the ring, not to look for a
// corrupt row.
func OpenWithRing(ring *vaultkey.Ring, rowKeyID *string, storedProjectKey, encryptedVault []byte) (*Vault, error) {
	if ring == nil {
		return OpenUnwrapped(storedProjectKey, encryptedVault)
	}
	masterKey, err := ring.Key(vaultkey.RowKeyID(rowKeyID))
	if err != nil {
		return nil, err
	}
	defer clearBytes(masterKey)
	return OpenWrapped(masterKey, storedProjectKey, encryptedVault)
}

// RewriteWithRing is OpenWithRing's counterpart for RewriteWrapped. The data
// row is re-encrypted under the same project key; the key row and its kid are
// not touched.
func RewriteWithRing(ring *vaultkey.Ring, rowKeyID *string, storedProjectKey, encryptedVault []byte, mutations []Mutation) ([]byte, error) {
	if ring == nil {
		return RewriteUnwrapped(storedProjectKey, encryptedVault, mutations)
	}
	masterKey, err := ring.Key(vaultkey.RowKeyID(rowKeyID))
	if err != nil {
		return nil, err
	}
	defer clearBytes(masterKey)
	return RewriteWrapped(masterKey, storedProjectKey, encryptedVault, mutations)
}
