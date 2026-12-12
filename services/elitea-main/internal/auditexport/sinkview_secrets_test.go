package auditexport

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// secretNameCheck is the CHECK of elitea_runtime.audit_export_sink_secrets
// (shared migration 0380).
var secretNameCheck = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// Every secret an administrator sink can be given is in its type's read
// model, fits the table's name CHECK and is one the store parses; and once
// stored, the read model shows it set. The registry (sinkTypes) is the one
// source: a secret added to a type and forgotten in the read model, or the
// other way round, fails here without a database.
func TestReadModelListsEverySecretATypeTakes(t *testing.T) {
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	for typ, spec := range sinkTypes {
		listed := SealedSecretNames(typ)
		if len(listed) == 0 {
			t.Fatalf("type %s lists no secret", typ)
		}
		// The names a definition of the type can read, over its auth modes
		// and, for OAuth2, every client authentication.
		reads := map[string]bool{}
		for _, mode := range spec.authModes {
			for _, auth := range []string{"", OAuth2ClientSecret, OAuth2ClientAssertionCert, OAuth2ClientAssertionFile} {
				def := SinkDefinition{Type: typ, AuthMode: mode, Format: spec.formats[0], Options: map[string]any{}}
				if auth != "" {
					def.Options[OptionOAuth2ClientAuth] = auth
				}
				for _, name := range sealedReadsOf(def).all() {
					reads[name] = true
				}
			}
		}
		for _, name := range spec.sealedSecrets {
			reads[name] = true
		}
		for name := range reads {
			if !slices.Contains(listed, name) {
				t.Errorf("type %s reads the secret %s, which its read model does not list", typ, name)
			}
		}
		for _, name := range listed {
			if !secretNameCheck.MatchString(name) {
				t.Errorf("type %s: secret name %s does not fit the table's CHECK", typ, name)
			}
			if err := parseSealedSecret(name, nil); err != nil && strings.Contains(err.Error(), "not a secret this release stores") {
				t.Errorf("type %s lists the secret %s, which the store does not take", typ, name)
			}
			stored := []storedSecret{{sink: "s1", name: name, at: at}}
			view := sinkView(AdminSink{ID: "s1", Type: typ, Enabled: true}, stored, true)
			found := false
			for _, s := range view.Secrets {
				if s.Name != name {
					if s.Set {
						t.Errorf("type %s: storing %s shows %s set", typ, name, s.Name)
					}
					continue
				}
				found = true
				if !s.Set || s.UpdatedAt == nil || !s.UpdatedAt.Equal(at) {
					t.Errorf("type %s: the stored secret %s is shown %+v", typ, name, s)
				}
			}
			if !found {
				t.Errorf("type %s: the read model has no row for %s", typ, name)
			}
		}
	}
}
