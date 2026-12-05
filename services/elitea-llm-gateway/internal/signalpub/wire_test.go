package signalpub

// The wire type against the case file elitea-main decodes
// (services/elitea-main/internal/securitysignal/testdata/
// gateway-signal-wire.json): the gateway encodes exactly those bytes, in
// that field order, on that subject.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

const wireFile = "../../../elitea-main/internal/securitysignal/testdata/gateway-signal-wire.json"

type wireCase struct {
	Name    string `json:"name"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func TestWireTypeMatchesTheSharedCases(t *testing.T) {
	raw, err := os.ReadFile(wireFile)
	if err != nil {
		t.Fatalf("the shared wire case file is required: %v", err)
	}
	var doc struct {
		Cases []wireCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var s Signal
			unmarshalStrict(t, []byte(c.Body), &s)
			if err := s.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			got, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, []byte(c.Body)) {
				t.Fatalf("encoded\n%s\nwant\n%s", got, c.Body)
			}
			if s.Type.Subject() != c.Subject {
				t.Fatalf("subject = %q, want %q", s.Type.Subject(), c.Subject)
			}
		})
	}
}

func TestSubjectIsOneTokenUnderTheStreamFilter(t *testing.T) {
	for typ, prefix := range map[string]string{
		"content.prompt_injection": SubjectPrefix, "egress.host_refused": SubjectPrefix,
		"access.authn_failed": VolumeSubjectPrefix, "resource.rate_limited": VolumeSubjectPrefix,
	} {
		st, err := ParseType(typ)
		if err != nil {
			t.Fatal(err)
		}
		rest := strings.TrimPrefix(st.Subject(), prefix)
		if rest == st.Subject() || strings.Contains(rest, ".") || rest == "" {
			t.Errorf("subject %q is not one token under %s*", st.Subject(), prefix)
		}
	}
}

func TestValidateRefusesValuesCastFromText(t *testing.T) {
	base := testSignal(t, 1, "content.prompt_injection")
	for name, mutate := range map[string]func(*Signal){
		"version":      func(s *Signal) { s.Version = 2 },
		"event id":     func(s *Signal) { s.EventID = "not-a-uuid" },
		"type":         func(s *Signal) { s.Type = "Content Prompt Injection" },
		"disposition":  func(s *Signal) { s.Disposition = "nuked" },
		"confidence":   func(s *Signal) { s.Confidence = "certain" },
		"label":        func(s *Signal) { s.Labels = Labels{"my password is hunter2"} },
		"labels":       func(s *Signal) { s.Labels = make(Labels, MaxLabels+1); fill(s.Labels) },
		"execution id": func(s *Signal) { s.ExecutionID = "exec 1\n" },
		"stage":        func(s *Signal) { s.Stage = "prompt" },
		"route":        func(s *Signal) { s.Route = "/llm?q=secret" },
		"origin":       func(s *Signal) { s.Origin = "client" },
		"time":         func(s *Signal) { s.Time = time.Time{} },
		"detector":     func(s *Signal) { s.Detector = &Detector{Component: "x", Name: "Bad Name", Type: "t"} },
		"locator":      func(s *Signal) { s.Locator = &Locator{PartIndex: 0, Start: 5, End: 1} },
		"negative id":  func(s *Signal) { s.UserID = -1 },
	} {
		s := base
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: Validate accepted %+v", name, s)
		}
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("the base signal: %v", err)
	}
}

func fill(l Labels) {
	for i := range l {
		l[i] = "a"
	}
}

func unmarshalStrict(t *testing.T, data []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
}

func decodeSig(t *testing.T, header string) []byte {
	t.Helper()
	enc, ok := strings.CutPrefix(header, SignatureScheme+":")
	if !ok {
		t.Fatalf("signature header %q has no scheme", header)
	}
	sig, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}
