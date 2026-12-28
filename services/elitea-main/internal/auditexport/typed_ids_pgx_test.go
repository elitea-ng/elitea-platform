package auditexport

import (
	"bytes"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Typed ids reach pgx as query arguments and scan targets all over the
// service. These tests pin that pgx treats a typed id as the GUID it holds: the
// same bytes on the wire as the plain uuid for every column type that takes a
// uuid, and the lower-case text for a text column.
func TestTypedIDsEncodeAsThePlainGUID(t *testing.T) {
	m := pgtype.NewMap()
	plain := uuid.UUID(objectids.V4FromTestNumber[objectids.ProjectID](42))
	for name, oid := range map[string]uint32{"uuid": pgtype.UUIDOID, "text": pgtype.TextOID} {
		for _, format := range []int16{pgtype.TextFormatCode, pgtype.BinaryFormatCode} {
			var wantValue any = pgtype.UUID{Bytes: plain, Valid: true}
			if oid == pgtype.TextOID {
				wantValue = plain.String()
			}
			want, err := m.Encode(oid, format, wantValue, nil)
			if err != nil {
				t.Fatal(err)
			}
			for label, value := range map[string]any{
				"project":      objectids.V4FromTestNumber[objectids.ProjectID](42),
				"toolkit":      objectids.V4FromTestNumber[objectids.ToolkitID](42),
				"application":  objectids.V4FromTestNumber[objectids.ApplicationID](42),
				"conversation": objectids.V4FromTestNumber[objectids.ConversationID](42),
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

func TestTypedIDSlicesEncodeAsUUIDArrays(t *testing.T) {
	m := pgtype.NewMap()
	ids := []objectids.ProjectID{
		objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.V4FromTestNumber[objectids.ProjectID](2),
		objectids.V4FromTestNumber[objectids.ProjectID](3),
	}
	plain := make([]pgtype.UUID, len(ids))
	for i, id := range ids {
		plain[i] = pgtype.UUID{Bytes: id, Valid: true}
	}
	for _, format := range []int16{pgtype.TextFormatCode, pgtype.BinaryFormatCode} {
		want, err := m.Encode(pgtype.UUIDArrayOID, format, plain, nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := m.Encode(pgtype.UUIDArrayOID, format, ids, nil)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("format %d: typed %q (%v), plain %q", format, got, err, want)
		}
	}
}

// The relay reads the optional project of an admin audit row (a uuid column)
// straight into a typed id, and a NULL stays nil.
func TestOptionalProjectScansIntoTheTypedID(t *testing.T) {
	m := pgtype.NewMap()
	want := objectids.V4FromTestNumber[objectids.ProjectID](42)
	var value *objectids.ProjectID
	if err := m.Scan(pgtype.UUIDOID, pgtype.TextFormatCode, []byte(want.String()), &value); err != nil {
		t.Fatal(err)
	}
	if value == nil || *value != want {
		t.Fatalf("got %v, want %v", value, want)
	}
	if err := m.Scan(pgtype.UUIDOID, pgtype.TextFormatCode, nil, &value); err != nil {
		t.Fatalf("NULL: %v", err)
	}
	if value != nil {
		t.Fatalf("NULL gave %v", *value)
	}
	one, two := objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.V4FromTestNumber[objectids.ProjectID](2)
	var sinks []objectids.ProjectID
	if err := m.Scan(pgtype.UUIDArrayOID, pgtype.TextFormatCode, []byte("{"+one.String()+","+two.String()+"}"), &sinks); err != nil || len(sinks) != 2 || sinks[1] != two {
		t.Fatalf("array scan: %v %v", sinks, err)
	}
}
