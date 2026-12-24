package auditexport

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5/pgtype"
)

// The relay reads the optional project of an admin audit row (an int4
// column) straight into a typed id, and a NULL stays nil.
func TestOptionalProjectScansIntoTheTypedID(t *testing.T) {
	m := pgtype.NewMap()
	for _, oid := range []uint32{pgtype.Int4OID, pgtype.Int8OID} {
		var value *objectids.ProjectID
		if err := m.Scan(oid, pgtype.TextFormatCode, []byte("42"), &value); err != nil {
			t.Fatalf("oid %d: %v", oid, err)
		}
		if value == nil || *value != 42 {
			t.Fatalf("oid %d: got %v, want 42", oid, value)
		}
		if err := m.Scan(oid, pgtype.TextFormatCode, nil, &value); err != nil {
			t.Fatalf("oid %d NULL: %v", oid, err)
		}
		if value != nil {
			t.Fatalf("oid %d: NULL gave %v", oid, *value)
		}
	}
	var sinks []objectids.ProjectID
	if err := m.Scan(pgtype.Int8ArrayOID, pgtype.TextFormatCode, []byte("{1,2}"), &sinks); err != nil || len(sinks) != 2 || sinks[1] != 2 {
		t.Fatalf("array scan: %v %v", sinks, err)
	}
}
