package authsvc

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// SignBaselinePAT makes a personal access token in the legacy format: an
// HS512 JWT over {uuid, expires}, the payload the Python runtime issued.
//
// NO PRODUCTION PATH CALLS IT (issue 2961). The platform never signs a
// stored row again: a person's new token and every token the platform
// issues are in the v2 format (pat_v2.go), and the legacy reader of
// LocalValidator stays only for the tokens that exist. This function is the
// test fixture of that reader, for this package and the others that test
// it. no_remint_test.go fails when a non-test file references it.
func SignBaselinePAT(secret []byte, tokenUUID *string, expiresAt *time.Time) (string, error) {
	if len(secret) == 0 {
		return "", errors.New("PAT signing key is required")
	}
	var expires *string
	if expiresAt != nil {
		value := expiresAt.Format("2006-01-02T15:04")
		expires = &value
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS512, issuedTokenClaims{
		UUID:    tokenUUID,
		Expires: expires,
	})
	return token.SignedString(secret)
}

type issuedTokenClaims struct {
	UUID    *string `json:"uuid"`
	Expires *string `json:"expires"`
	jwt.RegisteredClaims
}
