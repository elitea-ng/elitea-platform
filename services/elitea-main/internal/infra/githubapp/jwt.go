// Package githubapp signs a GitHub App's own JWT and mints installation access
// tokens with it, for the Go paths that read GitHub with a `github`
// credential: the credential's Test connection (configurations) and the
// cloud workspace upload (storage, #3886).
//
// The Rust connectors client (libs/rust/connectors/src/github/app_token.rs,
// #3855) does the same for the toolkit tools, indexing and the cloud push;
// a Go service cannot link it, and asking a Rust service for a token would
// move the token across a process boundary. This package keeps the same
// rules: the token is narrowed to the one repository a request names, is
// held only for the request that minted it, and no token, key or GitHub
// answer reaches an error or a log.
package githubapp

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// jwtLifetime is how long the minted JWT is valid, measured from its own iat.
// GitHub refuses an App JWT whose exp is more than ten minutes after its iat,
// so ten minutes is both the documented maximum and the whole life a caller
// needs: the token is minted, spent on one or two requests, and dropped.
const jwtLifetime = 10 * time.Minute

// clockSkew backdates iat. GitHub refuses a JWT issued in its own future, and
// a host clock a second or two ahead of GitHub's is ordinary. The skew is
// taken OUT of the ten minutes rather than added to them, so exp - iat stays
// within the limit above.
const clockSkew = 60 * time.Second

// JWT mints the App's own bearer token.
//
// now is a parameter so a test can pin the window rather than assert on a
// clock. The returned error is for the caller's control flow only: callers
// map it to one fixed message, and nothing derived from the key is in it.
func JWT(appID, privateKeyPEM string, now time.Time) (string, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return "", errors.New("the credential names no GitHub App id")
	}
	key, err := ParseRSAPrivateKey(privateKeyPEM)
	if err != nil {
		return "", err
	}
	issued := now.Add(-clockSkew)
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    appID,
		IssuedAt:  jwt.NewNumericDate(issued),
		ExpiresAt: jwt.NewNumericDate(issued.Add(jwtLifetime)),
	})
	return token.SignedString(key)
}

// ParseRSAPrivateKey reads the PEM GitHub hands out when an App key is
// created.
//
// GitHub issues PKCS#1 ("BEGIN RSA PRIVATE KEY"); a key round-tripped through
// other tooling often comes back as PKCS#8 ("BEGIN PRIVATE KEY"), so both are
// accepted. A key whose line breaks were lost on the way in (a single-line
// paste, #3900) is rebuilt first; see normalizePEM. Nothing derived from the
// input reaches an error message: every failure is one of the static errors
// below.
func ParseRSAPrivateKey(privateKeyPEM string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(normalizePEM(strings.TrimSpace(privateKeyPEM))))
	if block == nil {
		return nil, errors.New("the stored GitHub App key is not a PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the stored GitHub App key is not a readable private key")
	}
	key, isRSA := parsed.(*rsa.PrivateKey)
	if !isRSA {
		// GitHub App keys are RSA. Anything else cannot sign the RS256 JWT the
		// API requires, so it is unusable rather than merely unexpected.
		return nil, errors.New("the stored GitHub App key is not an RSA key")
	}
	return key, nil
}
