package publicproject

import (
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func lookupFrom(pairs map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := pairs[name]
		return value, ok
	}
}

var (
	guidA = objectids.ProjectIDFromTestNumber(7)
	guidB = objectids.ProjectIDFromTestNumber(9)
)

func TestResolve(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		env        map[string]string
		want       objectids.ProjectID
		wantSource string
		wantDepr   []string
	}{
		{
			name: "nothing set gives no public project",
			env:  map[string]string{},
		},
		{
			name:       "the canonical name wins",
			env:        map[string]string{Canonical: guidA.String()},
			want:       guidA,
			wantSource: Canonical,
		},
		{
			name:       "a deprecated name still resolves and is reported",
			env:        map[string]string{"PUBLIC_PROJECT_ID": guidB.String()},
			want:       guidB,
			wantSource: "PUBLIC_PROJECT_ID",
			wantDepr:   []string{"PUBLIC_PROJECT_ID"},
		},
		{
			name:       "SHARED_PROJECT_ID is an alias, not a second project",
			env:        map[string]string{"SHARED_PROJECT_ID": guidA.String()},
			want:       guidA,
			wantSource: "SHARED_PROJECT_ID",
			wantDepr:   []string{"SHARED_PROJECT_ID"},
		},
		{
			name: "agreeing aliases are accepted and all reported",
			env: map[string]string{
				Canonical:           guidA.String(),
				"AI_PROJECT_ID":     guidA.String(),
				"PUBLIC_PROJECT_ID": guidA.String(),
				"SHARED_PROJECT_ID": guidA.String(),
			},
			want:       guidA,
			wantSource: Canonical,
			wantDepr:   []string{"AI_PROJECT_ID", "PUBLIC_PROJECT_ID", "SHARED_PROJECT_ID"},
		},
		{
			name:       "an empty deprecated name is not a value",
			env:        map[string]string{Canonical: guidA.String(), "PUBLIC_PROJECT_ID": ""},
			want:       guidA,
			wantSource: Canonical,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Resolve(lookupFrom(tc.env))
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got.ID != tc.want {
				t.Errorf("ID = %s, want %s", got.ID, tc.want)
			}
			if got.Source != tc.wantSource {
				t.Errorf("Source = %q, want %q", got.Source, tc.wantSource)
			}
			if strings.Join(got.DeprecatedNames, ",") != strings.Join(tc.wantDepr, ",") {
				t.Errorf("DeprecatedNames = %v, want %v", got.DeprecatedNames, tc.wantDepr)
			}
		})
	}
}

func TestResolveRefusesAnOldNumberWithAClearText(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"1", "99", "007"} {
		_, err := Resolve(lookupFrom(map[string]string{Canonical: value}))
		if !errors.Is(err, ErrNumber) {
			t.Fatalf("%q: want ErrNumber, got %v", value, err)
		}
		for _, want := range []string{Canonical, "GUID", "upgrade"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: the refusal %q must mention %q", value, err.Error(), want)
			}
		}
	}
}

func TestResolveRefusesWhatIsNotAGUID(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "canonical against a deprecated alias",
			env:  map[string]string{Canonical: guidA.String(), "PUBLIC_PROJECT_ID": guidB.String()},
			want: "name different public projects",
		},
		{
			name: "two deprecated aliases",
			env:  map[string]string{"PUBLIC_PROJECT_ID": guidA.String(), "SHARED_PROJECT_ID": guidB.String()},
			want: "name different public projects",
		},
		{
			name: "a value that is not a project id",
			env:  map[string]string{Canonical: "not-a-guid"},
			want: "is invalid",
		},
		{
			name: "the nil GUID is not a project id",
			env:  map[string]string{"SHARED_PROJECT_ID": "00000000-0000-0000-0000-000000000000"},
			want: "is invalid",
		},
		{
			name: "upper case is not the form the database writes",
			env:  map[string]string{Canonical: "0B7C6F9E-2A4D-4D38-9A51-6F1D3C2B7E10"},
			want: "is invalid",
		},
		{
			name: "a number and a GUID",
			env:  map[string]string{Canonical: guidA.String(), "PUBLIC_PROJECT_ID": "7"},
			want: "a project is a GUID now",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Resolve(lookupFrom(tc.env))
			if err == nil {
				t.Fatal("expected a refusal, got none")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestResolveRequiresLookup(t *testing.T) {
	t.Parallel()
	if _, err := Resolve(nil); err == nil {
		t.Fatal("expected a refusal for a nil lookup")
	}
	if _, err := ResolveLegacy(nil); err == nil {
		t.Fatal("expected a refusal for a nil lookup")
	}
}

func TestID(t *testing.T) {
	clear := func(t *testing.T) {
		t.Helper()
		for _, name := range names() {
			t.Setenv(name, "")
		}
	}

	t.Run("unset gives no public project", func(t *testing.T) {
		clear(t)
		if got := ID(); got.Valid() {
			t.Errorf("ID() = %s, want the zero id", got)
		}
		if got := IDString(); got != "" {
			t.Errorf("IDString() = %q, want empty", got)
		}
	})

	t.Run("the canonical name wins over an alias", func(t *testing.T) {
		clear(t)
		t.Setenv(Canonical, guidA.String())
		t.Setenv("PUBLIC_PROJECT_ID", guidB.String())
		if got := ID(); got != guidA {
			t.Errorf("ID() = %s, want %s", got, guidA)
		}
		if got := IDString(); got != guidA.String() {
			t.Errorf("IDString() = %q, want %q", got, guidA.String())
		}
	})

	t.Run("an unusable value falls through rather than failing a request", func(t *testing.T) {
		clear(t)
		t.Setenv(Canonical, "6")
		t.Setenv("SHARED_PROJECT_ID", guidB.String())
		if got := ID(); got != guidB {
			t.Errorf("ID() = %s, want %s", got, guidB)
		}
	})

	t.Run("a number alone is no public project", func(t *testing.T) {
		clear(t)
		t.Setenv(Canonical, "1")
		if got := ID(); got.Valid() {
			t.Errorf("ID() = %s, want the zero id", got)
		}
	})
}

func TestResolveLegacyReadsOldNumbersAndGUIDs(t *testing.T) {
	t.Parallel()

	res, err := ResolveLegacy(lookupFrom(map[string]string{Canonical: "007", "AI_PROJECT_ID": "7"}))
	if err != nil || res.Number != 7 || res.Source != Canonical {
		t.Fatalf("number: %+v, %v", res, err)
	}
	res, err = ResolveLegacy(lookupFrom(map[string]string{}))
	if err != nil || res.Number != 0 || res.Source != "" {
		t.Fatalf("unset: %+v, %v", res, err)
	}
	// A GUID has no number; it is a setting, so Source says so.
	res, err = ResolveLegacy(lookupFrom(map[string]string{Canonical: guidA.String()}))
	if err != nil || res.Number != 0 || res.Source != Canonical {
		t.Fatalf("guid: %+v, %v", res, err)
	}
	for _, env := range []map[string]string{
		{Canonical: "7", "PUBLIC_PROJECT_ID": "8"},
		{Canonical: guidA.String(), "PUBLIC_PROJECT_ID": "7"},
		{Canonical: "0"},
		{Canonical: "x"},
	} {
		if _, err := ResolveLegacy(lookupFrom(env)); err == nil {
			t.Fatalf("%v: expected a refusal", env)
		}
	}
}
