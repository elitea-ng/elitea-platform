package signalpub

// ADR-0058 E1.3 (#2344) on the gateway side: the signer frames and signs
// exactly the bytes of the shared case file, which elitea-main's verifier
// test reads too (services/elitea-main/internal/securitysignal/
// signature_test.go). The keys are the fixed-seed test keys of
// services/elitea-main/internal/securitysignal/keys/testdata/
// key-formats.json, so the signatures are deterministic.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
)

const framesFile = "../../../elitea-main/internal/securitysignal/testdata/signed-frames.json"

type frameCase struct {
	Name        string `json:"name"`
	KeyID       string `json:"key_id"`
	Subject     string `json:"subject"`
	EventID     string `json:"event_id"`
	Body        string `json:"body_base64"`
	Framed      string `json:"framed_hex"`
	Signature   string `json:"signature_header"`
	NewestSigns bool   `json:"newest_signs"`
}

type framesDoc struct {
	KeyFormatsFile  string      `json:"key_formats_file"`
	PrivateKeysCase string      `json:"private_keys_case"`
	PublicKeysCase  string      `json:"public_keys_case"`
	Cases           []frameCase `json:"cases"`
}

// readFrames reads the shared case file and the key cases it names. A
// missing file fails, never skips: it pins the framing in two modules.
func readFrames(t *testing.T) (doc framesDoc, private, public string) {
	t.Helper()
	raw, err := os.ReadFile(framesFile)
	if err != nil {
		t.Fatalf("the shared frame case file is required: %v", err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("the frame case file has no cases")
	}
	formats, err := os.ReadFile(filepath.Join(filepath.Dir(framesFile), doc.KeyFormatsFile))
	if err != nil {
		t.Fatalf("the key format case file is required: %v", err)
	}
	var kf struct {
		Cases []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(formats, &kf); err != nil {
		t.Fatal(err)
	}
	for _, c := range kf.Cases {
		switch c.Name {
		case doc.PrivateKeysCase:
			private = c.Content
		case doc.PublicKeysCase:
			public = c.Content
		}
	}
	if private == "" || public == "" {
		t.Fatalf("key-formats.json has no case %q or %q", doc.PrivateKeysCase, doc.PublicKeysCase)
	}
	return doc, private, public
}

func (c frameCase) body(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(c.Body)
	if err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	return b
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// loadSigning loads the gateway signing key through the real loader.
func loadSigning(t *testing.T, content string) *signalkeys.Set {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signing.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return signalkeys.Load(signalkeys.Config{Logger: discard(), Lookup: func(name string) (string, bool) {
		if name == signalkeys.SigningKeyFileEnv {
			return path, true
		}
		return "", false
	}})
}

func message(c frameCase, body []byte) *nats.Msg {
	msg := nats.NewMsg(c.Subject)
	msg.Header.Set(nats.MsgIdHdr, c.EventID)
	msg.Data = body
	return msg
}

// TestSignerMatchesTheSharedFrames: the framed bytes of every case, and the
// signer's headers on every case the newest key signs, are exactly those of
// the case file; the retiring key of a rotation, signing the same frame,
// gives the case's signature too.
func TestSignerMatchesTheSharedFrames(t *testing.T) {
	doc, private, public := readFrames(t)
	signer := New(loadSigning(t, private).Signer())
	if !signer.On() {
		t.Fatal("the signer must be on with a signing key")
	}
	privs, err := signalkeys.ParsePrivate([]byte(private))
	if err != nil {
		t.Fatal(err)
	}
	pubs, err := signalkeys.ParsePublic([]byte(public))
	if err != nil {
		t.Fatal(err)
	}
	signed := 0
	for _, c := range doc.Cases {
		body := c.body(t)
		framed := FrameSignedBytes(c.KeyID, c.Subject, c.EventID, body)
		if got := hex.EncodeToString(framed); got != c.Framed {
			t.Errorf("%s: framed bytes\n got %s\nwant %s", c.Name, got, c.Framed)
		}
		if c.NewestSigns {
			msg := message(c, bytes.Clone(body))
			if err := signer.Sign(msg); err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			signed++
			if got := msg.Header.Get(HeaderSignatureKeyID); got != c.KeyID {
				t.Errorf("%s: key id %q, want %q", c.Name, got, c.KeyID)
			}
			if got := msg.Header.Get(HeaderSignature); got != c.Signature {
				t.Errorf("%s: signature header\n got %s\nwant %s", c.Name, got, c.Signature)
			}
			if !bytes.Equal(msg.Data, body) || msg.Header.Get(nats.MsgIdHdr) != c.EventID || msg.Subject != c.Subject {
				t.Errorf("%s: signing changed the message", c.Name)
			}
		}
		for _, k := range privs {
			if k.ID != c.KeyID {
				continue
			}
			if SignatureScheme+":"+base64.StdEncoding.EncodeToString(ed25519.Sign(k.Key, framed)) != c.Signature {
				t.Errorf("%s: the fixed-seed key %s does not give the case's signature", c.Name, k.ID)
			}
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(c.Signature, SignatureScheme+":"))
			if err := signalkeys.Verify(pubs, framed, signalkeys.Signature{KeyID: c.KeyID, Bytes: raw}); err != nil {
				t.Errorf("%s: the public keys do not verify the case: %v", c.Name, err)
			}
		}
	}
	if signed == 0 {
		t.Fatal("no case is signed by the newest key")
	}
	if got := signer.Counts()[ResultSigned]; got != int64(signed) {
		t.Errorf("signed count %d, want %d", got, signed)
	}
}

// TestSignatureCoversSubjectEventIDAndBody: a change to the body, the
// subject or the event id after signing no longer verifies.
func TestSignatureCoversSubjectEventIDAndBody(t *testing.T) {
	doc, private, public := readFrames(t)
	pubs, err := signalkeys.ParsePublic([]byte(public))
	if err != nil {
		t.Fatal(err)
	}
	signer := New(loadSigning(t, private).Signer())
	c := doc.Cases[0]
	body := c.body(t)
	msg := message(c, bytes.Clone(body))
	if err := signer.Sign(msg); err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(msg.Header.Get(HeaderSignature), SignatureScheme+":"))
	sig := signalkeys.Signature{KeyID: msg.Header.Get(HeaderSignatureKeyID), Bytes: raw}
	if err := signalkeys.Verify(pubs, FrameSignedBytes(sig.KeyID, msg.Subject, c.EventID, msg.Data), sig); err != nil {
		t.Fatalf("the signed message does not verify: %v", err)
	}
	changed := bytes.Clone(body)
	changed[len(changed)-1] ^= 1
	for name, framed := range map[string][]byte{
		"body":     FrameSignedBytes(sig.KeyID, c.Subject, c.EventID, changed),
		"subject":  FrameSignedBytes(sig.KeyID, c.Subject+".x", c.EventID, body),
		"event id": FrameSignedBytes(sig.KeyID, c.Subject, c.EventID+"0", body),
	} {
		if err := signalkeys.Verify(pubs, framed, sig); !errors.Is(err, signalkeys.ErrBadSignature) {
			t.Errorf("a changed %s: %v, want a bad signature", name, err)
		}
	}
}

// TestSignerOffWithNoKey: with no signing key configured the signer reports
// itself off, Sign leaves the message unsigned and counts key_missing, and
// nothing panics (a nil signer and a nil key source too).
func TestSignerOffWithNoKey(t *testing.T) {
	doc, _, _ := readFrames(t)
	c := doc.Cases[0]
	for name, signer := range map[string]*Signer{
		"no key configured": New(signalkeys.Load(signalkeys.Config{Logger: discard()}).Signer()),
		"nil key source":    New(nil),
		"nil signer":        nil,
	} {
		if signer.On() {
			t.Errorf("%s: On must be false", name)
		}
		msg := message(c, c.body(t))
		if err := signer.Sign(msg); !errors.Is(err, ErrSigningOff) {
			t.Errorf("%s: Sign = %v, want ErrSigningOff", name, err)
		}
		if msg.Header.Get(HeaderSignature) != "" || msg.Header.Get(HeaderSignatureKeyID) != "" {
			t.Errorf("%s: an off signer must not add headers", name)
		}
		if signer != nil && signer.Counts()[ResultKeyMissing] != 1 {
			t.Errorf("%s: counts %v, want one key_missing", name, signer.Counts())
		}
	}
}

// TestSignerRefusesAMessageWithoutEventID: the event id is part of the
// signed bytes, so a message without exactly one is not signed.
func TestSignerRefusesAMessageWithoutEventID(t *testing.T) {
	doc, private, _ := readFrames(t)
	signer := New(loadSigning(t, private).Signer())
	c := doc.Cases[0]
	noID := nats.NewMsg(c.Subject)
	twoIDs := message(c, nil)
	twoIDs.Header.Add(nats.MsgIdHdr, "another")
	newline := message(c, nil)
	newline.Header.Set(nats.MsgIdHdr, "a\nb")
	for name, msg := range map[string]*nats.Msg{"no event id": noID, "two event ids": twoIDs, "a line break": newline, "no subject": nats.NewMsg(""), "nil": nil} {
		if err := signer.Sign(msg); !errors.Is(err, ErrBadMessage) {
			t.Errorf("%s: %v, want ErrBadMessage", name, err)
		}
	}
	if got := signer.Counts()[ResultBadMessage]; got != 5 {
		t.Errorf("bad_message count %d, want 5", got)
	}
}

// TestSignReplacesEarlierHeaders: signing twice leaves one signature.
func TestSignReplacesEarlierHeaders(t *testing.T) {
	doc, private, _ := readFrames(t)
	signer := New(loadSigning(t, private).Signer())
	c := doc.Cases[0]
	msg := message(c, c.body(t))
	msg.Header.Add(HeaderSignature, "ed25519:forged")
	msg.Header.Add(HeaderSignatureKeyID, "forged")
	if err := signer.Sign(msg); err != nil {
		t.Fatal(err)
	}
	if len(msg.Header.Values(HeaderSignature)) != 1 || len(msg.Header.Values(HeaderSignatureKeyID)) != 1 || msg.Header.Get(HeaderSignature) != c.Signature {
		t.Errorf("headers after signing: %v", msg.Header)
	}
}
