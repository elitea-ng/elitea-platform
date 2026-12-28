package securitysignal

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Two parties: an excerpt needs the platform ceiling, the sink's level and
// the project switch. Over the eight cells of (ceiling excerpt or not, sink
// excerpt or not, switch on or off) only the all-on cell is excerpt; every
// other cell clamps to reference (both levels still allow one) or lower.
func TestEffectiveContentLevelNeedsBothParties(t *testing.T) {
	for _, ceilingExcerpt := range []bool{false, true} {
		for _, sinkExcerpt := range []bool{false, true} {
			for _, on := range []bool{false, true} {
				in := ContentLevelInputs{Ceiling: ContentLevelReference, Sink: ContentLevelReference, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), ExcerptEnabled: on}
				if ceilingExcerpt {
					in.Ceiling = ContentLevelExcerpt
				}
				if sinkExcerpt {
					in.Sink = ContentLevelExcerpt
				}
				want := ContentLevelReference
				if ceilingExcerpt && sinkExcerpt && on {
					want = ContentLevelExcerpt
				}
				if got := EffectiveContentLevel(in); got != want {
					t.Errorf("%+v = %s, want %s", in, got, want)
				}
			}
		}
	}
}

func TestEffectiveContentLevelClamps(t *testing.T) {
	for name, tc := range map[string]struct {
		in   ContentLevelInputs
		want string
	}{
		"platform partition never excerpt": {ContentLevelInputs{Ceiling: ContentLevelExcerpt, Sink: ContentLevelExcerpt, ProjectID: objectids.ProjectIDFromTestNumber(uint64(0)), ExcerptEnabled: true}, ContentLevelReference},
		"metadata ceiling":                 {ContentLevelInputs{Ceiling: ContentLevelMetadata, Sink: ContentLevelExcerpt, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), ExcerptEnabled: true}, ContentLevelMetadata},
		"metadata sink":                    {ContentLevelInputs{Ceiling: ContentLevelExcerpt, Sink: ContentLevelMetadata, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), ExcerptEnabled: true}, ContentLevelMetadata},
		"reference under an excerpt cap":   {ContentLevelInputs{Ceiling: ContentLevelExcerpt, Sink: ContentLevelReference, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7))}, ContentLevelReference},
		"unknown ceiling":                  {ContentLevelInputs{Ceiling: "everything", Sink: ContentLevelExcerpt, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), ExcerptEnabled: true}, ContentLevelMetadata},
		"empty sink":                       {ContentLevelInputs{Ceiling: ContentLevelExcerpt, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), ExcerptEnabled: true}, ContentLevelMetadata},
	} {
		if got := EffectiveContentLevel(tc.in); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	if CarriesReference(ContentLevelMetadata) || !CarriesReference(ContentLevelReference) || !CarriesReference(ContentLevelExcerpt) || CarriesReference("") {
		t.Fatal("only reference and excerpt carry a reference")
	}
}
