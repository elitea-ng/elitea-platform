package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

const maxResumeCursorBytes = 8192
const resumeCursorLifetime = 24 * time.Hour

var errResumeCursor = errors.New("MCP resume cursor unavailable")

// ResumeCursorKeyLabel is the derivation label of the cursor key.
const ResumeCursorKeyLabel = "elitea/mcp-response-cursor/v1"

// ResumeCursorCodec uses the vault master key ring, so cursors survive Main
// replacement. The cursor is a result locator. Authentication and current
// permissions remain required.
//
// A cursor is sealed under the ring's active key id and names it. The vault
// key rotation does not re-seal cursors: one sealed under an older key id
// opens while that key id is in the ring and is refused after
// resumeCursorLifetime, so an operator keeps the old key id at least that
// long after switching the active one (issue 2957).
type ResumeCursorCodec struct{ aead *vaultseal.Sealer }

func NewResumeCursorCodec(ring *vaultkey.Ring) (*ResumeCursorCodec, error) {
	if ring == nil {
		return nil, errResumeCursor
	}
	aead, err := vaultseal.New(ring, ResumeCursorKeyLabel)
	if err != nil {
		return nil, err
	}
	return &ResumeCursorCodec{aead: aead}, nil
}

// Fields contain admission metadata only. No prompt, credential, or result is encoded.
type resumeCursor struct {
	ToolkitID            objectids.ToolkitID                          `json:"tk,omitzero"`
	ToolkitResult        *toolkitexecutionapp.ReadToolResultReference `json:"tr,omitempty"`
	StreamID             string                                       `json:"s"`
	ProjectID            objectids.ProjectID                          `json:"p"`
	ActorID              objectids.UserID                             `json:"a"`
	Scope                string                                       `json:"sc"`
	RequestID            json.RawMessage                              `json:"r"`
	ExecutionID          string                                       `json:"e"`
	ResponseMessageID    string                                       `json:"m"`
	ApplicationID        objectids.ApplicationID                      `json:"app,omitzero"`
	ApplicationVersionID objectids.ApplicationVersionID               `json:"v,omitzero"`
	ToolName             string                                       `json:"t"`
	ExpiresAt            int64                                        `json:"x"`
	Complete             bool                                         `json:"done,omitempty"`
}

func (c resumeCursor) valid(now time.Time) bool {
	agent := !c.ToolkitID.Valid() && c.ToolkitResult == nil && c.ResponseMessageID != "" && len(c.ResponseMessageID) <= 256 && c.ApplicationID.Valid() && c.ApplicationVersionID.Valid()
	toolkit := c.ToolkitID.Valid() && c.ToolkitResult != nil && c.ToolkitResult.Valid() && c.ToolkitResult.ExecutionID == c.ExecutionID && c.ResponseMessageID == "" && !c.ApplicationID.Valid() && !c.ApplicationVersionID.Valid()
	return (agent || toolkit) && c.StreamID != "" && len(c.StreamID) <= 64 && c.ProjectID.Valid() && c.ActorID.Valid() &&
		len(c.Scope) <= 256 && len(c.RequestID) > 0 && len(c.RequestID) <= 1024 && json.Valid(c.RequestID) &&
		c.ExecutionID != "" && len(c.ExecutionID) <= 256 && c.ToolName != "" && len(c.ToolName) <= 256 &&
		c.ExpiresAt > now.Unix() && c.ExpiresAt <= now.Add(resumeCursorLifetime).Unix()
}

func (c *ResumeCursorCodec) seal(value resumeCursor, now time.Time) (string, error) {
	if c == nil || !value.valid(now) {
		return "", errResumeCursor
	}
	plain, err := json.Marshal(value)
	if err != nil {
		return "", errResumeCursor
	}
	defer clear(plain)
	encoded := base64.RawURLEncoding.EncodeToString(c.aead.Seal(plain, []byte("mcp-response-v1")))
	if len(encoded) > maxResumeCursorBytes {
		return "", errResumeCursor
	}
	return encoded, nil
}

func (c *ResumeCursorCodec) open(encoded string, now time.Time) (resumeCursor, error) {
	if c == nil || len(encoded) == 0 || len(encoded) > maxResumeCursorBytes {
		return resumeCursor{}, errResumeCursor
	}
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return resumeCursor{}, errResumeCursor
	}
	plain, err := c.aead.Open(sealed, []byte("mcp-response-v1"))
	if err != nil {
		return resumeCursor{}, errResumeCursor
	}
	defer clear(plain)
	var value resumeCursor
	if json.Unmarshal(plain, &value) != nil || !value.valid(now) {
		return resumeCursor{}, errResumeCursor
	}
	return value, nil
}

func WithResumeCursorCodec(codec *ResumeCursorCodec) Option {
	return func(h *Handler) { h.resumeCodec = codec }
}
