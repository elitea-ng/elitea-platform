package auditexport

import (
	"bytes"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5/pgtype"
)

// Typed ids reach pgx as query arguments and scan targets all over the
// service. These tests pin that pgx treats a typed id as the plain number it
// holds: the same bytes on the wire for every column type that takes an
// integer. For a column type that takes no integer (text, bool) pgx refuses
// the plain number but writes a typed id through its String method; that is
// looser, not different, for every statement that works today.
func TestTypedIDsEncodeAsThePlainNumber(t *testing.T) {
	m := pgtype.NewMap()
	oids := map[string]uint32{
		"int2": pgtype.Int2OID, "int4": pgtype.Int4OID, "int8": pgtype.Int8OID, "numeric": pgtype.NumericOID,
		"text": pgtype.TextOID, "jsonb": pgtype.JSONBOID, "json": pgtype.JSONOID, "bool": pgtype.BoolOID,
	}
	for name, oid := range oids {
		for _, format := range []int16{pgtype.TextFormatCode, pgtype.BinaryFormatCode} {
			want, wantErr := m.Encode(oid, format, int64(42), nil)
			if wantErr != nil {
				continue
			}
			for label, value := range map[string]any{
				"project": objectids.ProjectID(42), "toolkit": objectids.ToolkitID(42),
				"application": objectids.ApplicationID(42), "conversation": objectids.ConversationID(42),
			} {
				got, err := m.Encode(oid, format, value, nil)
				if err != nil {
					t.Errorf("%s %s format %d: typed error %v, plain accepted", name, label, format, err)
					continue
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s %s format %d: typed %q, plain %q", name, label, format, got, want)
				}
			}
		}
	}
}

func TestTypedIDSlicesEncodeAsPlainArrays(t *testing.T) {
	m := pgtype.NewMap()
	for _, oid := range []uint32{pgtype.Int4ArrayOID, pgtype.Int8ArrayOID} {
		for _, format := range []int16{pgtype.TextFormatCode, pgtype.BinaryFormatCode} {
			want, err := m.Encode(oid, format, []int64{1, 2, 3}, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Encode(oid, format, []objectids.ProjectID{1, 2, 3}, nil)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("oid %d format %d: typed %q (%v), plain %q", oid, format, got, err, want)
			}
		}
	}
}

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
