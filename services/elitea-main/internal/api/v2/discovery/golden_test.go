package discovery

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// goldenPath is the discovery document the two native apps read in their own
// tests (apps/elitea-desktop/src-tauri/src/discovery.rs and
// apps/elitea-mobile/src/api/serverDiscovery.test.ts). It is what this
// package's handler answers, so an app that parses it parses what the server
// sends: a change of the answer shows here first, and an app that does not
// speak its contract fails its own test.
const goldenPath = "testdata/discovery.golden.json"

// TestDiscoveryDocumentMatchesTheGoldenFile serves the real handler (the real
// document, the real default policy, a registered native client) and compares
// the answer with the file the apps read. UPDATE_GOLDEN=1 rewrites the file.
func TestDiscoveryDocumentMatchesTheGoldenFile(t *testing.T) {
	h := NewHandler(Config{
		ServerVersion:  "9.0.0",
		DeploymentKind: DeploymentKindSelfHosted,
		PublicOrigin:   "https://ai.example.com",
		Brand:          brandResolver(t),
		NativeAuth: fakeNativeAuth{na: &NativeAuth{
			AuthorizationEndpoint:         "https://ai.example.com/api/v2/auth/native/authorize",
			TokenEndpoint:                 "https://ai.example.com/api/v2/auth/native/token",
			RevocationEndpoint:            "https://ai.example.com/api/v2/auth/native/revoke",
			CodeChallengeMethodsSupported: []string{"S256"},
		}},
		Attachments: AttachmentPolicy{
			MaxFiles: 10, MaxTotalBytes: 157286400, MaxFileBytes: 157286400, MaxImageBytes: 3145728,
			ChunkBytes: 5242880, AcceptedExtensions: []string{".pdf", ".png", ".txt"},
			MaxExtractBytes: 26214400, InlineImageMaxBytes: 49152,
			InlineImageFormats: []string{".png"}, InlineImageDownscale: true,
		},
	})
	rec := serve(h, http.MethodGet, Path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d", rec.Code)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, rec.Body.Bytes(), "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')

	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("%v (UPDATE_GOLDEN=1 writes it)", err)
	}
	if !bytes.Equal(want, pretty.Bytes()) {
		t.Fatalf("the discovery document differs from %s, which the desktop and mobile apps read in their tests;\n"+
			"if the change is meant, run UPDATE_GOLDEN=1 go test ./internal/api/v2/discovery -run TestDiscoveryDocumentMatchesTheGoldenFile\n"+
			"and check that both apps still speak client_contract %q.\ngot:\n%s", goldenPath, ClientContract, pretty.String())
	}
}
