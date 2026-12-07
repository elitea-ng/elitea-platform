package securitysignal

// The start-up digest's comparison (ADR-0058 E0.15b, issue 2641) without a
// database: a secret without the deployment key is compared as present or
// absent only and labelled; the labels stay within the bound.

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type noKeys struct{}

func (noKeys) DigestKeys() ([]DigestKey, error) { return nil, errors.New("no key") }

func fingerprintsWith(ks KeySource, files map[string]string) bootDigestDoc {
	ing := NewIngester(IngesterConfig{Keys: ks})
	return ing.bootFingerprints(BootDigestConfig{
		Variables: []BootVariable{{Name: "ELITEA_AUDIT_EXPORT_OTLP_HEADERS_FILE", Kind: BootSecretFile}},
		Lookup: func(k string) (string, bool) {
			if k == "ELITEA_AUDIT_EXPORT_OTLP_HEADERS_FILE" {
				return "/h.json", true
			}
			return "", false
		},
		ReadFile: func(p string) ([]byte, error) {
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("absent")
		},
	})
}

func TestBootDigestWithoutTheKeyComparesPresenceOnly(t *testing.T) {
	a := fingerprintsWith(noKeys{}, map[string]string{"/h.json": "secret-one"})
	b := fingerprintsWith(noKeys{}, map[string]string{"/h.json": "secret-two"})
	var res BootDigestResult
	compareBootDigests(a, b, &res)
	if len(res.SinkKeys) != 0 {
		t.Fatalf("a content change without the key was named: %v", res.SinkKeys)
	}
	gone := fingerprintsWith(noKeys{}, nil)
	res = BootDigestResult{}
	compareBootDigests(a, gone, &res)
	if !slices.Equal(res.SinkKeys, []string{"ELITEA_AUDIT_EXPORT_OTLP_HEADERS_FILE#content"}) || !res.sinkBlind {
		t.Fatalf("a removed secret without the key: %+v", res)
	}
	in := bootSignals(res, "d", time.Unix(0, 0))
	if len(in) != 1 || !slices.Contains(in[0].Labels, LabelFingerprintUnavailable) {
		t.Fatalf("signals %+v, want one labelled fingerprint:unavailable", in)
	}
	for _, fp := range a.Keys {
		if strings.Contains(fp, "secret-one") {
			t.Fatal("a fingerprint holds the secret")
		}
	}
}

func TestBootSignalLabelsAreBounded(t *testing.T) {
	var keys []string
	for n := range 20 {
		keys = append(keys, "ELITEA_SECURITY_SIGNALS_X"+strconv.Itoa(n))
	}
	in := bootSignals(BootDigestResult{ControlKeys: keys}, "d", time.Unix(0, 0))
	if len(in) != 1 || len(in[0].Labels) > maxLabels {
		t.Fatalf("labels %v", in)
	}
	if !slices.Contains(in[0].Labels, LabelKeysMore+"8") || in[0].AttributeValue != ChangeHelmValueChanged {
		t.Fatalf("labels %v", in[0].Labels)
	}
}
