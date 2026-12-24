package db

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The typed ids travel to and from PostgreSQL through pgx as plain numbers.
// This pins that for every id type, as a scalar, a pointer and a slice, in
// the text and the binary wire format, for a 4 byte and an 8 byte column,
// without a database.

type idKind interface {
	objectids.ProjectID | objectids.ApplicationID | objectids.ApplicationVersionID |
		objectids.ToolkitID | objectids.SkillID | objectids.SkillVersionID |
		objectids.AgentTeamID | objectids.ConversationID
}

func roundTripID[T idKind](t *testing.T, name string) {
	t.Helper()
	m := pgtype.NewMap()
	for _, format := range []int16{pgtype.TextFormatCode, pgtype.BinaryFormatCode} {
		for _, columns := range []struct {
			scalar uint32
			array  uint32
		}{
			{pgtype.Int4OID, pgtype.Int4ArrayOID},
			{pgtype.Int8OID, pgtype.Int8ArrayOID},
		} {
			// scalar
			want := T(41)
			data, err := m.Encode(columns.scalar, format, want, nil)
			require.NoError(t, err, name)
			var got T
			require.NoError(t, m.Scan(columns.scalar, format, data, &got), name)
			require.Equal(t, want, got, name)

			// pointer, set
			data, err = m.Encode(columns.scalar, format, &want, nil)
			require.NoError(t, err, name)
			var gotPtr *T
			require.NoError(t, m.Scan(columns.scalar, format, data, &gotPtr), name)
			require.NotNil(t, gotPtr, name)
			require.Equal(t, want, *gotPtr, name)

			// pointer, nil is NULL
			var none *T
			data, err = m.Encode(columns.scalar, format, none, nil)
			require.NoError(t, err, name)
			require.Nil(t, data, name)
			gotPtr = new(T)
			require.NoError(t, m.Scan(columns.scalar, format, nil, &gotPtr), name)
			require.Nil(t, gotPtr, name)

			// slice
			list := []T{7, 8, 9}
			data, err = m.Encode(columns.array, format, list, nil)
			require.NoError(t, err, name)
			var gotList []T
			require.NoError(t, m.Scan(columns.array, format, data, &gotList), name)
			require.Equal(t, list, gotList, name)
		}
	}
}

func TestTypedIDsEncodeAndScanThroughPgx(t *testing.T) {
	t.Parallel()
	roundTripID[objectids.ProjectID](t, "project")
	roundTripID[objectids.ApplicationID](t, "application")
	roundTripID[objectids.ApplicationVersionID](t, "application version")
	roundTripID[objectids.ToolkitID](t, "toolkit")
	roundTripID[objectids.SkillID](t, "skill")
	roundTripID[objectids.SkillVersionID](t, "skill version")
	roundTripID[objectids.AgentTeamID](t, "agent team")
	roundTripID[objectids.ConversationID](t, "conversation")
}

// A number too large for a 4 byte column is refused, as it was for int64.
func TestTypedIDOutOfRangeForAnInt4ColumnIsRefused(t *testing.T) {
	t.Parallel()
	m := pgtype.NewMap()
	_, err := m.Encode(pgtype.Int4OID, pgtype.BinaryFormatCode, objectids.ProjectID(1<<31), nil)
	require.Error(t, err)
}
