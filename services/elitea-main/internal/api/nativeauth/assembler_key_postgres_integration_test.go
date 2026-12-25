package nativeauth_test

// The desktop assembler key (ADR-0058 §3, story E9.10a) against the real
// tables: registration and replacement, the callers that are refused, the
// removal on every revocation reason of revokeFamily, and the cascade.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// assemblerKeyPair is a deterministic test key from a one-byte seed.
func assemblerKeyPair(seed byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	return private.Public().(ed25519.PublicKey), private
}

// registrationBody is a valid registration of the key from seed for deviceID.
func registrationBody(deviceID string, seed byte) map[string]string {
	public, private := assemblerKeyPair(seed)
	proof := ed25519.Sign(private, domain.AssemblerKeyProofMessage(deviceID, public))
	return map[string]string{
		"public_key": base64.RawURLEncoding.EncodeToString(public),
		"proof":      base64.RawURLEncoding.EncodeToString(proof),
	}
}

// nonCanonical answers another spelling of an unpadded base64url value of 32
// bytes: its last character keeps its 4 data bits and sets the 2 unused ones,
// so it decodes to the same bytes in a lenient decoder.
func nonCanonical(value string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, value[len(value)-1])
	return value[:len(value)-1] + string(alphabet[last|0b11])
}

func assemblerKeyTarget(deviceID string) string {
	return nativeapi.DevicesPath + "/" + deviceID + "/assembler_key"
}

// assemblerKeyCall sends a PUT (body non-nil) or GET to the device's route.
func (s *stack) assemblerKeyCall(deviceID string, body any, options ...requestOption) *httptest.ResponseRecorder {
	s.t.Helper()
	method, reader := http.MethodGet, (*bytes.Reader)(nil)
	if raw, ok := body.(json.RawMessage); ok {
		method, reader = http.MethodPut, bytes.NewReader(raw) // sent as is, malformed or not
	} else if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		method, reader = http.MethodPut, bytes.NewReader(raw)
	}
	var request *http.Request
	if reader != nil {
		request = httptest.NewRequest(method, assemblerKeyTarget(deviceID), reader)
		request.Header.Set("Content-Type", "application/json")
	} else {
		request = httptest.NewRequest(method, assemblerKeyTarget(deviceID), nil)
	}
	for _, option := range options {
		option(request)
	}
	recorder := httptest.NewRecorder()
	s.router.ServeHTTP(recorder, request)
	return recorder
}

func bearerOf(accessToken string) requestOption {
	return withHeader("Authorization", "Bearer "+accessToken)
}

// desktop signs a user in on a macOS device.
func (s *stack) desktop(userID objectids.UserID, email string) tokenResponse {
	s.t.Helper()
	return s.exchange(s.signInWith(userID, email, map[string]string{"platform": "macos"}))
}

func (s *stack) assemblerKeyRows(deviceID string) int {
	s.t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_auth.native_device_assembler_keys WHERE session_id = $1`, deviceID).Scan(&n); err != nil {
		s.t.Fatalf("count assembler keys: %v", err)
	}
	return n
}

func (s *stack) mustRegister(device tokenResponse, seed byte) nativeapi.AssemblerKeyAnswer {
	s.t.Helper()
	recorder := s.assemblerKeyCall(device.DeviceID, registrationBody(device.DeviceID, seed), bearerOf(device.AccessToken))
	if recorder.Code != http.StatusOK {
		s.t.Fatalf("register = %d %s", recorder.Code, recorder.Body.String())
	}
	var answer nativeapi.AssemblerKeyAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		s.t.Fatal(err)
	}
	return answer
}

func TestAssemblerKeyIsRegisteredReadBackAndReplaced(t *testing.T) {
	s := newStack(t)
	alice := s.seedUser("alice.assembler@example.test")
	laptop := s.desktop(alice, "alice.assembler@example.test")

	// No key yet.
	if recorder := s.assemblerKeyCall(laptop.DeviceID, nil, bearerOf(laptop.AccessToken)); recorder.Code != http.StatusNotFound ||
		!strings.Contains(recorder.Body.String(), nativeapi.CodeAssemblerKeyNotRegistered) {
		t.Fatalf("read before registration = %d %s", recorder.Code, recorder.Body.String())
	}

	first, _ := assemblerKeyPair(1)
	registered := s.mustRegister(laptop, 1)
	if registered.KeyID != domain.AssemblerKeyID(first) || registered.Replaced || registered.RegisteredAt.IsZero() {
		t.Fatalf("first registration = %+v", registered)
	}
	read := s.assemblerKeyCall(laptop.DeviceID, nil, bearerOf(laptop.AccessToken))
	var info nativeapi.AssemblerKeyAnswer
	if read.Code != http.StatusOK || json.Unmarshal(read.Body.Bytes(), &info) != nil || info.KeyID != registered.KeyID {
		t.Fatalf("read back = %d %s", read.Code, read.Body.String())
	}
	// The answer never carries key material.
	if strings.Contains(read.Body.String(), "public_key") || strings.Contains(read.Body.String(), registrationBody(laptop.DeviceID, 1)["public_key"]) {
		t.Fatalf("the read answer carries the key: %s", read.Body.String())
	}

	// A second registration replaces the first, at once.
	second, _ := assemblerKeyPair(2)
	replaced := s.mustRegister(laptop, 2)
	if replaced.KeyID != domain.AssemblerKeyID(second) || !replaced.Replaced {
		t.Fatalf("replacement = %+v", replaced)
	}
	if s.assemblerKeyRows(laptop.DeviceID) != 1 {
		t.Fatal("one key per device: the replacement must not add a row")
	}
	anchor := s.anchorOf(laptop.DeviceID)
	stored, err := s.store.AssemblerKeyByAnchor(context.Background(), anchor.String())
	if err != nil || !stored.PublicKey.Equal(second) || stored.SessionID != laptop.DeviceID {
		t.Fatalf("key by anchor = %+v, %v; want the replacement", stored, err)
	}

	// The anchor is a token GUID: upper case and text that is not a GUID name no
	// anchor, and the read answers "not registered", never a server error.
	for _, spelling := range []string{strings.ToUpper(anchor.String()), "7", "not-a-guid", ""} {
		if _, err := s.store.AssemblerKeyByAnchor(context.Background(), spelling); !errors.Is(err, domain.ErrAssemblerKeyNotRegistered) {
			t.Fatalf("key by the anchor %q = %v, want not registered", spelling, err)
		}
	}

	// Each registration and replacement is audited with the key id, never
	// the key.
	actions := strings.Join(s.audit.actions(), "\n")
	if !strings.Contains(actions, "registered: key "+registered.KeyID) || !strings.Contains(actions, "replaced: key "+replaced.KeyID) {
		t.Fatalf("audit actions = %q", actions)
	}
	if strings.Contains(actions, registrationBody(laptop.DeviceID, 2)["public_key"]) {
		t.Fatal("an audit row carries the key")
	}
}

func TestAssemblerKeyRefusesCallersThatAreNotTheDevice(t *testing.T) {
	s := newStack(t)
	alice := s.seedUser("alice.refused@example.test")
	laptop := s.desktop(alice, "alice.refused@example.test")
	body := registrationBody(laptop.DeviceID, 3)

	// Unauthenticated: the group's 401.
	if recorder := s.assemblerKeyCall(laptop.DeviceID, body); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated register = %d", recorder.Code)
	}
	if recorder := s.assemblerKeyCall(laptop.DeviceID, nil); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read = %d", recorder.Code)
	}
	// A browser session of the same user.
	browser := withCookies(sessionCookie(alice, "alice.refused@example.test"))
	for _, recorder := range []*httptest.ResponseRecorder{
		s.assemblerKeyCall(laptop.DeviceID, body, browser),
		s.assemblerKeyCall(laptop.DeviceID, nil, browser),
	} {
		if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), nativeapi.CodeAssemblerKeyNativeSessionRequired) {
			t.Fatalf("browser session = %d %s", recorder.Code, recorder.Body.String())
		}
	}
	// A personal access token: a token principal of the same user with no
	// native client (what the PAT validator yields).
	pat := auth.User{ID: alice.String(), UserID: alice.String(), TokenID: objectids.TokenIDFromTestNumber(4242).String(),
		AuthType: "token", CredentialKind: auth.CredentialKindToken}
	for _, call := range []struct {
		method  string
		handler http.HandlerFunc
	}{{http.MethodPut, s.handler.RegisterAssemblerKey}, {http.MethodGet, s.handler.GetAssemblerKey}} {
		router := chi.NewRouter()
		router.Method(call.method, nativeapi.AssemblerKeyPath, call.handler)
		raw, _ := json.Marshal(body)
		request := httptest.NewRequest(call.method, assemblerKeyTarget(laptop.DeviceID), bytes.NewReader(raw))
		request = request.WithContext(auth.ContextWithUser(request.Context(), pat))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), nativeapi.CodeAssemblerKeyNativeSessionRequired) {
			t.Fatalf("personal access token %s = %d %s", call.method, recorder.Code, recorder.Body.String())
		}
	}
	if s.assemblerKeyRows(laptop.DeviceID) != 0 {
		t.Fatal("a refused caller registered a key")
	}
}

func TestAssemblerKeyRegistrationRefusals(t *testing.T) {
	s := newStack(t)
	alice := s.seedUser("alice.table@example.test")
	bob := s.seedUser("bob.table@example.test")
	laptop := s.desktop(alice, "alice.table@example.test")
	otherLaptop := s.desktop(alice, "alice.table@example.test")
	phone := s.exchange(s.signInWith(alice, "alice.table@example.test", map[string]string{"platform": "ios"}))
	tablet := s.exchange(s.signInWith(alice, "alice.table@example.test", map[string]string{"platform": "android"}))
	bobs := s.desktop(bob, "bob.table@example.test")

	public, _ := assemblerKeyPair(4)
	_, stranger := assemblerKeyPair(5)
	wrongProof := map[string]string{
		"public_key": base64.RawURLEncoding.EncodeToString(public),
		"proof": base64.RawURLEncoding.EncodeToString(
			ed25519.Sign(stranger, domain.AssemblerKeyProofMessage(laptop.DeviceID, public))),
	}
	otherDeviceProof := registrationBody(otherLaptop.DeviceID, 4) // signed for another device id
	shortKey := registrationBody(laptop.DeviceID, 4)
	shortKey["public_key"] = base64.RawURLEncoding.EncodeToString(public[:31])
	// One key has one spelling: a line break inside a valid key, and a key
	// whose last character carries non-zero trailing bits, are refused.
	brokenKey := registrationBody(laptop.DeviceID, 4)
	brokenKey["public_key"] = brokenKey["public_key"][:10] + "\n" + brokenKey["public_key"][10:]
	trailingBits := registrationBody(laptop.DeviceID, 4)
	trailingBits["public_key"] = nonCanonical(trailingBits["public_key"])
	validJSON, _ := json.Marshal(registrationBody(laptop.DeviceID, 4))
	malformed := json.RawMessage(`{"public_key":`)

	cases := []struct {
		name     string
		device   string
		token    string
		body     any
		status   int
		contains string
	}{
		{"a proof by another key", laptop.DeviceID, laptop.AccessToken, wrongProof, http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
		{"a proof over another device id", laptop.DeviceID, laptop.AccessToken, otherDeviceProof, http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
		{"a key of 31 bytes", laptop.DeviceID, laptop.AccessToken, shortKey, http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
		{"not JSON", laptop.DeviceID, laptop.AccessToken, "not an object", http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
		{"another user's device", bobs.DeviceID, laptop.AccessToken, registrationBody(bobs.DeviceID, 4), http.StatusNotFound, "not_found"},
		{"the caller's other desktop", otherLaptop.DeviceID, laptop.AccessToken, registrationBody(otherLaptop.DeviceID, 4), http.StatusNotFound, "not_found"},
		{"an unknown device", "00000000-0000-0000-0000-000000000099", laptop.AccessToken, registrationBody("00000000-0000-0000-0000-000000000099", 4), http.StatusNotFound, "not_found"},
		{"an ios device", phone.DeviceID, phone.AccessToken, registrationBody(phone.DeviceID, 4), http.StatusForbidden, nativeapi.CodeAssemblerKeyDesktopOnly},
		{"an android device", tablet.DeviceID, tablet.AccessToken, registrationBody(tablet.DeviceID, 4), http.StatusForbidden, nativeapi.CodeAssemblerKeyDesktopOnly},
		{"an android device with a bad proof", tablet.DeviceID, tablet.AccessToken, wrongProof, http.StatusForbidden, nativeapi.CodeAssemblerKeyDesktopOnly},
		{"another user's device with a bad proof", bobs.DeviceID, laptop.AccessToken, wrongProof, http.StatusNotFound, "not_found"},
		{"another user's device with malformed JSON", bobs.DeviceID, laptop.AccessToken, malformed, http.StatusNotFound, "not_found"},
		{"an android device with malformed JSON", tablet.DeviceID, tablet.AccessToken, malformed, http.StatusForbidden, nativeapi.CodeAssemblerKeyDesktopOnly},
		{"malformed JSON", laptop.DeviceID, laptop.AccessToken, malformed, http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
		{"data after the object", laptop.DeviceID, laptop.AccessToken, json.RawMessage(string(validJSON) + `{}`), http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
		{"a line break in the key", laptop.DeviceID, laptop.AccessToken, brokenKey, http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
		{"non-zero trailing bits in the key", laptop.DeviceID, laptop.AccessToken, trailingBits, http.StatusBadRequest, nativeapi.CodeAssemblerKeyInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := s.assemblerKeyCall(tc.device, tc.body, bearerOf(tc.token))
			if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), tc.contains) {
				t.Fatalf("= %d %s, want %d %s", recorder.Code, recorder.Body.String(), tc.status, tc.contains)
			}
		})
	}
	// Reads follow the same rule: only the caller's own desktop.
	if recorder := s.assemblerKeyCall(bobs.DeviceID, nil, bearerOf(laptop.AccessToken)); recorder.Code != http.StatusNotFound {
		t.Fatalf("reading bob's device = %d", recorder.Code)
	}
	if recorder := s.assemblerKeyCall(phone.DeviceID, nil, bearerOf(phone.AccessToken)); recorder.Code != http.StatusForbidden {
		t.Fatalf("reading an ios device = %d", recorder.Code)
	}
	var keys int
	_ = s.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_auth.native_device_assembler_keys`).Scan(&keys)
	if keys != 0 {
		t.Fatalf("%d keys stored by refused registrations", keys)
	}
}

func TestRevokingTheDeviceRemovesItsAssemblerKey(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		revoke func(s *stack, alice objectids.UserID, laptop tokenResponse)
	}{
		{"the user route", domain.ReasonUser, func(s *stack, alice objectids.UserID, laptop tokenResponse) {
			phone := s.exchange(s.signIn(alice, "alice.revoke@example.test"))
			if status, body := s.bearer(http.MethodDelete, nativeapi.DevicesPath+"/"+laptop.DeviceID, phone.AccessToken); status != http.StatusNoContent {
				s.t.Fatalf("user revoke = %d %s", status, body)
			}
		}},
		{"the admin route", domain.ReasonAdmin, func(s *stack, alice objectids.UserID, laptop tokenResponse) {
			admin := s.exchange(s.signIn(alice, "alice.revoke@example.test"))
			if status, body := s.bearer(http.MethodDelete, "/api/v2/admin/native_devices/administration/"+laptop.DeviceID, admin.AccessToken); status != http.StatusNoContent {
				s.t.Fatalf("admin revoke = %d %s", status, body)
			}
		}},
		{"refresh-token reuse", domain.ReasonRefreshReuse, func(s *stack, _ objectids.UserID, laptop tokenResponse) {
			if rotated, _ := s.refresh(laptop.RefreshToken); rotated.Code != http.StatusOK {
				s.t.Fatalf("refresh = %d", rotated.Code)
			}
			s.advance(time.Minute)
			if reused, _ := s.refresh(laptop.RefreshToken); reused.Code != http.StatusUnauthorized {
				s.t.Fatalf("reuse = %d", reused.Code)
			}
		}},
		{"sign-out", domain.ReasonSignedOut, func(s *stack, _ objectids.UserID, laptop tokenResponse) {
			revoke := s.do(http.MethodPost, nativeapi.RevokePath, url.Values{"token": {laptop.RefreshToken}, "client_id": {testClientID}})
			if revoke.Code != http.StatusOK {
				s.t.Fatalf("sign-out = %d %s", revoke.Code, revoke.Body.String())
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStack(t, withRedelivery(30*time.Second))
			alice := s.seedUser("alice.revoke@example.test")
			laptop := s.desktop(alice, "alice.revoke@example.test")
			s.mustRegister(laptop, 6)
			anchor := s.anchorOf(laptop.DeviceID).String()
			tc.revoke(s, alice, laptop)
			if got := reason(s.family(laptop.DeviceID)); got != tc.reason {
				t.Fatalf("revoke reason = %q, want %q", got, tc.reason)
			}
			if s.assemblerKeyRows(laptop.DeviceID) != 0 {
				t.Fatal("a revoked device still has its assembler key")
			}
			if _, err := s.store.AssemblerKeyByAnchor(context.Background(), anchor); !errors.Is(err, domain.ErrAssemblerKeyNotRegistered) {
				t.Fatalf("key by the old anchor = %v", err)
			}
			// The session row remains, revoked, for the registry.
			if s.family(laptop.DeviceID).revokedAt == nil {
				t.Fatal("the session row must remain, revoked")
			}
		})
	}
}

func TestDeactivationRemovesTheAssemblerKey(t *testing.T) {
	s := newStack(t)
	alice := s.seedUser("alice.deactivated@example.test")
	laptop := s.desktop(alice, "alice.deactivated@example.test")
	s.mustRegister(laptop, 7)
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := domain.RevokeUserSessions(ctx, tx, alice, domain.ReasonUserDeactivated, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if s.assemblerKeyRows(laptop.DeviceID) != 0 {
		t.Fatal("deactivation left the assembler key")
	}
}

func TestAssemblerKeyCascadesWithTheSessionRow(t *testing.T) {
	s := newStack(t)
	alice := s.seedUser("alice.cascade@example.test")
	laptop := s.desktop(alice, "alice.cascade@example.test")
	s.mustRegister(laptop, 8)
	if _, err := s.pool.Exec(context.Background(),
		`DELETE FROM elitea_auth.native_sessions WHERE id = $1`, laptop.DeviceID); err != nil {
		t.Fatalf("delete the session row: %v", err)
	}
	if s.assemblerKeyRows(laptop.DeviceID) != 0 {
		t.Fatal("the key must cascade with its session row")
	}
}
