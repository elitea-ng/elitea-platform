package natsconn

import (
	"errors"
	"strings"
	"testing"
)

func TestCredentialChangeRoundTrip(t *testing.T) {
	for _, c := range []CredentialChange{
		{OwnerProjectID: 7, ConfigurationID: "6f1c2d4e-0000-4000-8000-000000000001"},
		{OwnerProjectID: 7, ConfigurationID: "42"},
		{OwnerProjectID: 1},
		{OwnerProjectID: 1, Models: true},
	} {
		raw, err := EncodeCredentialChange(c)
		if err != nil {
			t.Fatalf("encode %+v: %v", c, err)
		}
		if len(raw) > MaxCredentialChangeBytes {
			t.Fatalf("payload %d bytes, above the bound", len(raw))
		}
		got, err := DecodeCredentialChange(raw)
		if err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		c.Version = CredentialChangeVersion
		if got != c {
			t.Fatalf("round trip = %+v, want %+v", got, c)
		}
	}
}

func TestCredentialChangeCarriesNoValue(t *testing.T) {
	raw, err := EncodeCredentialChange(CredentialChange{OwnerProjectID: 7, ConfigurationID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"v":1,"owner_project_id":7,"configuration_id":"42"}` {
		t.Fatalf("payload = %s", raw)
	}
}

func TestCredentialChangeRefusals(t *testing.T) {
	if _, err := EncodeCredentialChange(CredentialChange{}); !errors.Is(err, ErrCredentialChangeMalformed) {
		t.Fatalf("encode zero = %v", err)
	}
	if _, err := EncodeCredentialChange(CredentialChange{OwnerProjectID: 7, ConfigurationID: "{{secret.A}}"}); !errors.Is(err, ErrCredentialChangeMalformed) {
		t.Fatalf("encode a reference as id = %v", err)
	}
	for raw, want := range map[string]error{
		strings.Repeat(" ", MaxCredentialChangeBytes+1): ErrCredentialChangeTooLarge,
		`not json`:                                                           ErrCredentialChangeMalformed,
		`{"v":2,"owner_project_id":7}`:                                       ErrCredentialChangeVersion,
		`{"v":1,"owner_project_id":0}`:                                       ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":-3}`:                                      ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":7,"configuration_id":"../x"}`:             ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":7,"secret":"sk-live"}`:                    ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":7}{"v":1,"owner_project_id":8}`:           ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":"7"}`:                                     ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":7,"configuration_id":"42","models":true}`: ErrCredentialChangeMalformed,
	} {
		if _, err := DecodeCredentialChange([]byte(raw)); !errors.Is(err, want) {
			t.Errorf("decode %.40q = %v, want %v", raw, err, want)
		}
	}
}
