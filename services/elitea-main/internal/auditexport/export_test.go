package auditexport

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewExportPoolForTest gives the external test package (which may import
// securitysignal/ocsf, itself an importer of this package) the isolated
// migrated database of the integration tests.
func NewExportPoolForTest(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newExportPool(t)
}

// The planted person of the identity tests, for the external ocsf format
// test (ADR-0058 E4.6).
const (
	PlantedUserForTest      = plantedUser
	PlantedEmailForTest     = plantedEmail
	PlantedSurrogateForTest = plantedSurrogate
)

// FourSourcesForTest is one event of each source naming the planted person,
// as the relay hands them to a sink.
func FourSourcesForTest() []Event { return fourSources() }

// PseudonymousSinkForTest puts inner behind the identity transform of a
// pseudonymous sink named name, the way Build does.
func PseudonymousSinkForTest(inner Sink, name string) Sink {
	return NewIdentitySink(namedSink{Sink: inner, name: name}, name,
		fixedModes{name: {Mode: IdentityPseudonymous}}, fixedPseudonymKeys{name: sinkKey("pk1", "p")},
		fixedSubjects{plantedUser: plantedSurrogate})
}
