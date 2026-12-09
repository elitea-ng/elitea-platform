package securitysignal

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateListing = flag.Bool("update", false, "rewrite the published security signal listing")

// repoRoot is the repository root seen from this package.
const repoRoot = "../../../.."

// TestPublishedListingMatchesTheRegistry keeps the published listing equal
// to the registry, and refuses a changed registry under an unchanged
// TaxonomyVersion. Regenerate with:
//
//	go test ./internal/securitysignal -run TestPublishedListingMatchesTheRegistry -update
func TestPublishedListingMatchesTheRegistry(t *testing.T) {
	want, err := Builtin().ListingJSON()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repoRoot, ListingPath)
	if *updateListing {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the published listing: %v", err)
	}
	if bytes.Equal(got, want) {
		return
	}
	var published Listing
	if err := json.Unmarshal(got, &published); err == nil && published.TaxonomyVersion == TaxonomyVersion {
		var current Listing
		if err := json.Unmarshal(want, &current); err == nil && !sameEntries(published, current) {
			t.Fatalf("the registry changed but TaxonomyVersion is still %s: raise it, then regenerate %s with -update", TaxonomyVersion, ListingPath)
		}
	}
	t.Fatalf("%s is out of date: regenerate it with -update", ListingPath)
}

func sameEntries(a, b Listing) bool {
	ra, _ := json.Marshal(struct {
		T []ListingType
		D []ListingDetector
	}{a.Types, a.Detectors})
	rb, _ := json.Marshal(struct {
		T []ListingType
		D []ListingDetector
	}{b.Types, b.Detectors})
	return bytes.Equal(ra, rb)
}

func TestListingNamesEveryTypeOnce(t *testing.T) {
	listing := Builtin().Listing()
	if listing.TaxonomyVersion != TaxonomyVersion || listing.DefaultWindowS != 60 {
		t.Fatalf("version %q window %d", listing.TaxonomyVersion, listing.DefaultWindowS)
	}
	if len(listing.Types) != len(Builtin().Types()) {
		t.Fatalf("%d listed, %d registered", len(listing.Types), len(Builtin().Types()))
	}
	for _, lt := range listing.Types {
		window := int64(60)
		switch {
		case lt.NoCoalesce:
			window = 0
		case lt.Type == TypeAdminLocalSignin:
			window = 86400
		case lt.Type == TypeChainBroken:
			// One per hour while the scheduled verifier raises a break on
			// every pass (E3.12, issue 2386).
			window = 3600
		}
		if lt.Floor != IsFloorType(lt.Type) || len(lt.Severity) == 0 || lt.WindowS != window {
			t.Errorf("%s: %+v", lt.Type, lt)
		}
	}
}
