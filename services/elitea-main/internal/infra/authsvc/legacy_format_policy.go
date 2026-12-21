package authsvc

// The legacy-format sunset switch (issue 2961).
//
// A personal access token in the legacy format is an HS512 JWT over the
// row's uuid. Anyone who can read auth_core__token and holds the signing key
// can make one, and the row cannot say which ones exist. The v2 format
// (pat_v2.go) stores only a hash of a random secret. ELITEA_PAT_LEGACY_FORMAT
// decides what the validator does with a legacy token:
//
//	accept  the token authenticates, as before (an explicit opt-out for one
//	        more release);
//	warn    the token authenticates, the principal is marked
//	        (auth.User.LegacyFormatWarned, which the admin audit row records as
//	        credential_format = legacy), and the counter's result is "warned";
//	reject  (the default) the token is refused with ErrLegacyPATFormat
//	        (reason legacy_pat_format).
//
// Any other value stops the boot: a typo must not leave the old format on.
// The default became reject in the release after the one that introduced the
// switch (issue 3523).

import (
	"fmt"
	"os"
	"strings"
)

// LegacyFormatEnv is the switch's variable.
const LegacyFormatEnv = "ELITEA_PAT_LEGACY_FORMAT"

// LegacyFormatPolicy is what the validator does with a legacy-format token.
type LegacyFormatPolicy string

// The three policies. The zero value means LegacyFormatReject.
const (
	LegacyFormatAccept LegacyFormatPolicy = "accept"
	LegacyFormatWarn   LegacyFormatPolicy = "warn"
	LegacyFormatReject LegacyFormatPolicy = "reject"
)

// ParseLegacyFormatPolicy reads one value of the switch. Empty is the
// default, reject. The value is case-insensitive and trimmed.
func ParseLegacyFormatPolicy(value string) (LegacyFormatPolicy, error) {
	switch LegacyFormatPolicy(strings.ToLower(strings.TrimSpace(value))) {
	case LegacyFormatAccept:
		return LegacyFormatAccept, nil
	case LegacyFormatWarn:
		return LegacyFormatWarn, nil
	case "", LegacyFormatReject:
		return LegacyFormatReject, nil
	}
	return "", fmt.Errorf("%s must be accept, warn or reject", LegacyFormatEnv)
}

// LegacyFormatPolicyFromEnv reads the switch from the environment.
func LegacyFormatPolicyFromEnv() (LegacyFormatPolicy, error) {
	return ParseLegacyFormatPolicy(os.Getenv(LegacyFormatEnv))
}

// normalized maps the zero value to reject.
func (p LegacyFormatPolicy) normalized() LegacyFormatPolicy {
	if p == "" {
		return LegacyFormatReject
	}
	return p
}
