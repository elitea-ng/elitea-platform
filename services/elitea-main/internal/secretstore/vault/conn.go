package vault

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secretstore"
)

// Conn is the logged-in connection to a Vault or OpenBao for a caller that uses
// an engine other than KV v2: the Transit root of the project keys of the file
// encryption (internal/objectroots/transit). It has the TLS, login, token cache
// and redirect rules of the KV adapter, and no more.
type Conn struct{ c *client }

// ErrConnRefused and ErrConnUnavailable are what Do reports: the login or the
// request was refused, or no answer could be had. The request's own status is
// the caller's to read.
var (
	ErrConnRefused     = errors.New("vault: login or request refused")
	ErrConnUnavailable = errors.New("vault: no answer")
	// ErrConnEgress: the egress guard refused the address of the server. It is
	// a setting (the allowlist) and not an outage.
	ErrConnEgress = errors.New("vault: the egress guard refused the address")
)

const connOp secretstore.Op = "transit"

// Open builds the connection. It does not dial. Only Addr, CAPEM, AuthMethod,
// AuthMount, TokenFile, Namespace and DialContext of cfg are read.
func Open(cfg Config) (*Conn, error) {
	c, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Conn{c: c}, nil
}

// Do sends one request as role. path starts with /v1/. A 403 logs in again once.
// The error is ErrConnUnavailable when there was no answer (also a login that
// could not be tried) and ErrConnRefused when the login was refused or is
// misconfigured; its text names no URL and no token.
func (v *Conn) Do(ctx context.Context, role, method, path string, body []byte) (int, []byte, error) {
	status, raw, err := v.c.callRole(ctx, connOp, role, method, path, body)
	switch {
	case err == nil:
		return status, raw, nil
	case errors.Is(err, errEgressRefused):
		return 0, nil, ErrConnEgress
	case errors.Is(err, secretstore.ErrUnavailable):
		return 0, nil, ErrConnUnavailable
	}
	return 0, nil, ErrConnRefused
}
