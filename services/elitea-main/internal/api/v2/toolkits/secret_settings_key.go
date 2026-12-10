package toolkits

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"

// IsSecretSettingKey reports whether a toolkit settings key names a secret.
// The rule is the word rule in internal/credentialshape (#705), shared with
// the configuration write path and the plaintext credential report (#2964).
func IsSecretSettingKey(key string) bool {
	return credentialshape.IsSecretKey(key)
}
