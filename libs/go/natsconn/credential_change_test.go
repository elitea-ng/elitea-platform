package natsconn

import (
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const configuration = "00000000-0000-4000-8000-000000000042"

func project(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }

func TestCredentialChangeRoundTrip(t *testing.T) {
	for _, c := range []CredentialChange{
		{OwnerProjectID: project(7), ConfigurationID: "6f1c2d4e-0000-4000-8000-000000000001"},
		{OwnerProjectID: project(1)},
		{OwnerProjectID: project(1), Models: true},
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
	raw, err := EncodeCredentialChange(CredentialChange{OwnerProjectID: project(7), ConfigurationID: configuration})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","configuration_id":"`+configuration+`"}` {
		t.Fatalf("payload = %s", raw)
	}
}

func TestCredentialChangeRefusals(t *testing.T) {
	if _, err := EncodeCredentialChange(CredentialChange{}); !errors.Is(err, ErrCredentialChangeMalformed) {
		t.Fatalf("encode zero = %v", err)
	}
	if _, err := EncodeCredentialChange(CredentialChange{OwnerProjectID: project(7), ConfigurationID: "{{secret.A}}"}); !errors.Is(err, ErrCredentialChangeMalformed) {
		t.Fatalf("encode a reference as id = %v", err)
	}
	for raw, want := range map[string]error{
		strings.Repeat(" ", MaxCredentialChangeBytes+1): ErrCredentialChangeTooLarge,
		`not json`: ErrCredentialChangeMalformed,
		`{"v":2,"owner_project_id":"00000000-0000-0000-0000-000000000007"}`:                                                                  ErrCredentialChangeVersion,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000000"}`:                                                                  ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":-3}`:                                                                                                      ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","configuration_id":"../x"}`:                                        ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","secret":"sk-live"}`:                                               ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007"}{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000008"}`: ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":7}`:                                                                                                       ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","configuration_id":"` + configuration + `","models":true}`:         ErrCredentialChangeMalformed,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","configuration_id":"42"}`:                                          ErrCredentialChangeMalformed,
	} {
		if _, err := DecodeCredentialChange([]byte(raw)); !errors.Is(err, want) {
			t.Errorf("decode %.40q = %v, want %v", raw, err, want)
		}
	}
}
