//go:build conformance

package nativeclient_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The client contract major version each native app accepts, read from the
// apps' own source, so that this run against a real server asserts what the
// apps accept and not a number written here (issue 4791: both apps accepted
// only major 1 while the server answered 2.0, and nothing showed it).
var appContractMajors = []struct {
	app     string
	file    string
	pattern *regexp.Regexp
}{
	{"desktop", "../../apps/elitea-desktop/src-tauri/src/discovery.rs", regexp.MustCompile(`const SUPPORTED_CONTRACT_MAJOR:\s*u64\s*=\s*(\d+);`)},
	{"mobile", "../../apps/elitea-mobile/src/api/discovery.ts", regexp.MustCompile(`const SUPPORTED_CONTRACT_MAJOR\s*=\s*(\d+);`)},
}

// requireAppsAcceptContract fails when the discovery document of the server
// under test names a contract major that the desktop or the mobile app does
// not accept.
func requireAppsAcceptContract(t *testing.T, clientContract string) {
	t.Helper()
	major, _, found := strings.Cut(clientContract, ".")
	if !found {
		t.Fatalf("client_contract %q is not major.minor", clientContract)
	}
	for _, app := range appContractMajors {
		text, err := os.ReadFile(filepath.FromSlash(app.file))
		if err != nil {
			t.Fatalf("the %s app's source cannot be read: %v", app.app, err)
		}
		match := app.pattern.FindSubmatch(text)
		if match == nil {
			t.Fatalf("%s holds no SUPPORTED_CONTRACT_MAJOR", app.file)
		}
		accepted, err := strconv.Atoi(string(match[1]))
		if err != nil {
			t.Fatalf("%s: %v", app.file, err)
		}
		if strconv.Itoa(accepted) != major {
			t.Errorf("the server speaks client_contract %q; the %s app accepts major %d only, so it would refuse this server (%s)",
				clientContract, app.app, accepted, app.file)
		}
	}
}
