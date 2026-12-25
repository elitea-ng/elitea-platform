package nativeauth

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The desktop assembler key routes (ADR-0058 §3, story E9.10a), inside the
// /api/v2 group:
//
//	PUT /api/v2/auth/native/devices/{deviceID}/assembler_key   {public_key, proof}
//	GET /api/v2/auth/native/devices/{deviceID}/assembler_key   {key_id, registered_at}
//
// Only a native device session may call them, and only for the device whose
// access token authenticated the call (the anchor check); that device must be
// a desktop (macos, windows, linux). A personal access token or a browser
// session is 403 assembler_key_native_session_required; another device, the
// caller's own other devices included, is 404 so nothing is enumerated; a
// mobile device is 403 assembler_key_desktop_only. Like every
// /api/v2/auth/native/* route they answer 404 while no native client is
// registered (RegisteredOnly).

// AssemblerKeyPath is the route pattern, relative to the root.
const AssemblerKeyPath = DevicesPath + "/{deviceID}/assembler_key"

// The refusal codes of the assembler key routes.
const (
	CodeAssemblerKeyNativeSessionRequired = "assembler_key_native_session_required"
	CodeAssemblerKeyDesktopOnly           = "assembler_key_desktop_only"
	CodeAssemblerKeyInvalid               = "assembler_key_invalid"
	CodeAssemblerKeyNotRegistered         = "assembler_key_not_registered"
)

// maxAssemblerKeyBody bounds the registration body: a 32-byte key and a
// 64-byte signature in base64url are about 140 bytes.
const maxAssemblerKeyBody = 1 << 10

// AssemblerKeyRegistration is the PUT body.
type AssemblerKeyRegistration struct {
	PublicKey string `json:"public_key"`
	Proof     string `json:"proof"`
}

// AssemblerKeyAnswer is the answer of both routes: never the key.
type AssemblerKeyAnswer struct {
	domain.AssemblerKeyInfo
	// Replaced is true when a registration replaced the device's previous
	// key (PUT only).
	Replaced bool `json:"replaced,omitempty"`
}

// assemblerCaller answers the caller's user id and access token anchor when
// the caller is a native device session, or writes the refusal.
func assemblerCaller(w http.ResponseWriter, r *http.Request) (objectids.UserID, string, bool) {
	user, ok := auth.UserFromContext(r.Context())
	userID, resolved := user.OwningUserID()
	if !ok || !resolved {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return objectids.UserID{}, "", false
	}
	// Only the native access-token validator sets NativeClientID; a personal
	// access token, a browser session and every other credential leave it
	// empty, whatever the request carries.
	if user.NativeClientID == "" || user.TokenID == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error":             CodeAssemblerKeyNativeSessionRequired,
			"error_description": "an assembler key is registered with the device credential of a native sign-in",
		})
		return objectids.UserID{}, "", false
	}
	return userID, user.TokenID, true
}

func (h *Handler) assemblerKeyRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrDeviceNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	case errors.Is(err, domain.ErrAssemblerKeyDesktopOnly):
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": CodeAssemblerKeyDesktopOnly, "error_description": "only a desktop device has an assembler key",
		})
	case errors.Is(err, domain.ErrAssemblerKeyNotRegistered):
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": CodeAssemblerKeyNotRegistered, "error_description": "this device has no assembler key",
		})
	case errors.Is(err, domain.ErrAssemblerKeyInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":             CodeAssemblerKeyInvalid,
			"error_description": "public_key must be a 32-byte Ed25519 key and proof its signature over the registration message",
		})
	default:
		h.adminUnavailable(w, r, err)
	}
}

// decodeAssemblerKeyRegistration reads exactly one registration object (at
// most maxAssemblerKeyBody bytes, no unknown member, nothing after it).
func decodeAssemblerKeyRegistration(body io.Reader) (AssemblerKeyRegistration, error) {
	var registration AssemblerKeyRegistration
	decoder := json.NewDecoder(io.LimitReader(body, maxAssemblerKeyBody+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&registration); err != nil {
		return registration, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return registration, domain.ErrAssemblerKeyInvalid
	}
	return registration, nil
}

// RegisterAssemblerKey registers or replaces the caller's own desktop
// device's assembler key. The replacement takes effect at once.
func (h *Handler) RegisterAssemblerKey(w http.ResponseWriter, r *http.Request) {
	userID, tokenID, ok := assemblerCaller(w, r)
	if !ok {
		return
	}
	deviceID := strings.ToLower(chi.URLParam(r, "deviceID"))
	// The device is checked before the body is read, so a foreign or mobile
	// device answers the same whatever the body holds, malformed JSON
	// included. RegisterAssemblerKey checks it again under the row lock.
	if _, err := h.cfg.Store.AssemblerKeyOf(r.Context(), userID, tokenID, deviceID); err != nil &&
		!errors.Is(err, domain.ErrAssemblerKeyNotRegistered) {
		h.assemblerKeyRefused(w, r, err)
		return
	}
	body, err := decodeAssemblerKeyRegistration(r.Body)
	if err != nil {
		h.assemblerKeyRefused(w, r, domain.ErrAssemblerKeyInvalid)
		return
	}
	key, err := domain.ParseAssemblerKeyRegistration(deviceID, body.PublicKey, body.Proof)
	if err != nil {
		h.assemblerKeyRefused(w, r, err)
		return
	}
	info, replaced, err := h.cfg.Store.RegisterAssemblerKey(r.Context(), userID, tokenID, deviceID, key)
	if err != nil {
		h.assemblerKeyRefused(w, r, err)
		return
	}
	action := "Native device assembler key registered: key " + info.KeyID
	if replaced {
		action = "Native device assembler key replaced: key " + info.KeyID
	}
	status := int32(http.StatusOK)
	h.record(r.Context(), audit.Event{
		UserGUID: userPtr(userID), Action: action, HTTPMethod: http.MethodPut,
		HTTPRoute: AssemblerKeyPath, StatusCode: &status, EntityName: deviceID,
	})
	writeJSON(w, http.StatusOK, AssemblerKeyAnswer{AssemblerKeyInfo: info, Replaced: replaced})
}

// GetAssemblerKey answers the key id and registration time of the caller's
// own desktop device's key; never the key.
func (h *Handler) GetAssemblerKey(w http.ResponseWriter, r *http.Request) {
	userID, tokenID, ok := assemblerCaller(w, r)
	if !ok {
		return
	}
	info, err := h.cfg.Store.AssemblerKeyOf(r.Context(), userID, tokenID, strings.ToLower(chi.URLParam(r, "deviceID")))
	if err != nil {
		h.assemblerKeyRefused(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, AssemblerKeyAnswer{AssemblerKeyInfo: info})
}
