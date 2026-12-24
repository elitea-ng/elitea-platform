package natsconn

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// CredentialChangeSubject is the one subject on which elitea-main announces
// that a provider credential changed (issue #3515). The LLM gateway drops the
// cached secrets the event names, so the change applies on the next request
// and not at the end of GATEWAY_CREDENTIAL_CACHE_TTL.
//
// It is core NATS: at most once, no stream. A lost event costs at most one
// cache TTL, which stays the backstop. The subject is in elitea-main's own
// family, in the MAIN account. MAIN exports it to GATEWAY only, and GATEWAY
// imports it unmapped (deploy/helm/elitea/values.yaml; templates/nats/
// guards.yaml pins the pair). Only elitea-main may publish it, and only the
// gateway may subscribe to it.
const CredentialChangeSubject = "elitea.credentials.v1.changed"

// CredentialChangeVersion is the payload version this package writes and
// reads.
const CredentialChangeVersion = 1

// MaxCredentialChangeBytes bounds a payload before it is decoded.
const MaxCredentialChangeBytes = 256

// CredentialChange is the payload of one event. It names a row or a vault,
// never a value and never a secret name:
//
//   - OwnerProjectID and ConfigurationID: one ai_credentials row of that
//     project changed or was deleted (its secret fields, its shared flag, its
//     status). ConfigurationID is the gateway's id expression,
//     COALESCE(uuid::text, id::text).
//   - OwnerProjectID alone: that project's secret vault changed or was
//     removed, so every row that names one of its secrets can resolve to
//     another value.
//   - OwnerProjectID and Models: a model row of that project, or a routing
//     rule, changed or was deleted (issue #3501). Which credential rows a
//     model may use is decided from them, so every entry the gateway cached
//     for a model scope can be stale. ConfigurationID is then empty.
type CredentialChange struct {
	Version         int                 `json:"v"`
	OwnerProjectID  objectids.ProjectID `json:"owner_project_id"`
	ConfigurationID string              `json:"configuration_id,omitempty"`
	Models          bool                `json:"models,omitempty"`
}

// The reasons a payload is refused. Each is a bounded class for a log line
// and a counter, never the payload.
var (
	ErrCredentialChangeTooLarge  = errors.New("credential change: the payload is too large")
	ErrCredentialChangeMalformed = errors.New("credential change: the payload is malformed")
	ErrCredentialChangeVersion   = errors.New("credential change: unknown payload version")
)

// credentialConfigurationID is the shape of a configuration id: a row uuid or
// a positive numeric id, the two forms of COALESCE(uuid::text, id::text).
var credentialConfigurationID = regexp.MustCompile(`^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[1-9][0-9]{0,18})$`)

// Valid reports whether c names a positive project and, when it names a row,
// a configuration id of the accepted shape. A models event names no row.
func (c CredentialChange) Valid() bool {
	if !c.OwnerProjectID.Valid() || (c.Models && c.ConfigurationID != "") {
		return false
	}
	return c.ConfigurationID == "" || credentialConfigurationID.MatchString(c.ConfigurationID)
}

// EncodeCredentialChange writes the payload of c at the current version. A
// change that is not Valid is an error.
func EncodeCredentialChange(c CredentialChange) ([]byte, error) {
	c.Version = CredentialChangeVersion
	if !c.Valid() {
		return nil, ErrCredentialChangeMalformed
	}
	return json.Marshal(c)
}

// DecodeCredentialChange reads one payload. It refuses a payload above
// MaxCredentialChangeBytes before it decodes it, an unknown field, a version
// other than CredentialChangeVersion, and a change that is not Valid.
func DecodeCredentialChange(data []byte) (CredentialChange, error) {
	if len(data) > MaxCredentialChangeBytes {
		return CredentialChange{}, ErrCredentialChangeTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c CredentialChange
	if err := dec.Decode(&c); err != nil || dec.More() {
		return CredentialChange{}, ErrCredentialChangeMalformed
	}
	if c.Version != CredentialChangeVersion {
		return CredentialChange{}, ErrCredentialChangeVersion
	}
	if !c.Valid() {
		return CredentialChange{}, ErrCredentialChangeMalformed
	}
	return c, nil
}
