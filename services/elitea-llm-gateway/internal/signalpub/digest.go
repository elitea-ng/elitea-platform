package signalpub

// The keyed digest of untrusted content (ADR-0058 decision 3, "One poisoned
// document is one fact"; story E1.6b, issue 2647): the signal of a prompt
// injection carries a keyed digest of the untrusted part's text, so that the
// rules of elitea-main group one poisoned document across runs and across
// copies (derived.injection_source) without the text.
//
// It is an HMAC-SHA256 with the gateway's content digest key (internal/
// signalkeys, KindGatewayContentDigest), never a plain hash: a plain hash of
// a known string could be tested by anyone who guesses the string. The key
// is the same on every replica, so one text gives one digest across the
// deployment; texts that differ by one byte give unrelated digests. The
// construction is elitea-main's keyed value (internal/securitysignal/
// digest.go: length-prefixed fields under the domain label
// "elitea.security_signal.digest.v1" and the purpose "content") and the form
// is "<key id>:<64 lower-case hex>", so the key id shows which key made it
// and a rotation never joins two digests made with different keys.
//
// Without the key (missing or invalid) there is no digest and nothing else
// changes: the signal is published without one.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
)

// The domain label and purpose of a content digest: elitea-main's.
const (
	digestLabel    = "elitea.security_signal.digest.v1"
	purposeContent = "content"
)

// ContentDigestKeys is the source of the content digest key
// (signalkeys.Set).
type ContentDigestKeys interface {
	ContentDigestKeys() ([]signalkeys.SymmetricKey, error)
}

// ContentDigest is the keyed digest of text with the newest content digest
// key, and false when no key is held (or its id does not fit the keyed
// form).
func ContentDigest(keys ContentDigestKeys, text string) (Digest, bool) {
	if keys == nil {
		return "", false
	}
	held, err := keys.ContentDigestKeys()
	if err != nil || len(held) == 0 {
		return "", false
	}
	key := held[0]
	for _, k := range held[1:] {
		if k.Created.After(key.Created) {
			key = k
		}
	}
	if len(key.Secret) == 0 {
		return "", false
	}
	mac := hmac.New(sha256.New, key.Secret)
	writeField(mac, digestLabel)
	writeField(mac, purposeContent)
	writeField(mac, text)
	d, err := ParseDigest(key.ID + ":" + hex.EncodeToString(mac.Sum(nil)))
	if err != nil {
		return "", false
	}
	return d, true
}

func writeField(h hash.Hash, field string) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(field)))
	_, _ = h.Write(n[:])
	_, _ = h.Write([]byte(field))
}
