package vaultsealtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// RequireMovedIDs pins how a store's additional data changes at the switch to
// GUIDs (ADR-0068): for every envelope column of the table, the form after the
// switch is the table's own form with the id fields in guids (field position to
// GUID text) written as that text instead of the number, and nothing else
// differs. fields are the table's fields as the table reads them before the
// switch, with the numbers.
func RequireMovedIDs(t *testing.T, table vaultseal.Table, after func(column string, fields []any) ([]byte, error), fields []any, guids map[int]string) {
	t.Helper()
	next := append([]any(nil), fields...)
	want := map[string]string{}
	for i, guid := range guids {
		number, err := vaultseal.Int64(fields, i)
		require.NoError(t, err, "field %d of %s must be a number before the switch", i, table.Name)
		next[i] = guid
		want[fmt.Sprint(number)] = guid
	}
	require.NotEmpty(t, guids)
	for _, column := range table.Columns {
		before, err := table.AAD(column, fields)
		require.NoError(t, err, "%s.%s before", table.Name, column)
		switched, err := after(column, next)
		require.NoError(t, err, "%s.%s after", table.Name, column)
		require.NotEqual(t, before, switched)
		got := map[string]string{}
		requireSameBut(t, before, switched, got, table.Name+"."+column)
		require.Equal(t, want, got, "%s.%s: only the moving ids differ", table.Name, column)
	}
}

// requireSameBut compares the two documents token by token, in order, so a
// different order of keys or fields is a difference too. A number that became a
// string is recorded; anything else that differs fails.
func requireSameBut(t *testing.T, before, after []byte, differences map[string]string, where string) {
	t.Helper()
	a, b := json.NewDecoder(bytes.NewReader(before)), json.NewDecoder(bytes.NewReader(after))
	a.UseNumber()
	b.UseNumber()
	for i := 0; ; i++ {
		ta, errA := a.Token()
		tb, errB := b.Token()
		if errA == io.EOF || errB == io.EOF {
			require.Equal(t, errA, errB, "%s: the documents end at different places", where)
			return
		}
		require.NoError(t, errA, where)
		require.NoError(t, errB, where)
		if number, ok := ta.(json.Number); ok {
			if text, isText := tb.(string); isText {
				differences[number.String()] = text
				continue
			}
		}
		require.Equal(t, ta, tb, "%s, token %d", where, i)
	}
}
