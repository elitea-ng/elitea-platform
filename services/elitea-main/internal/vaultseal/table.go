package vaultseal

import (
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
)

// Table describes one table whose bytea columns hold envelopes of one
// derivation label, so the rotation (internal/vaultrotation) can count its
// rows per kid and re-seal the rows that are not on the active kid without
// knowing the store. The store package that owns the table declares it next
// to its additional data, so the two cannot drift: a re-sealed envelope is
// opened by the store's own reader in the rotation's integration test.
type Table struct {
	// Name is the store's name in reports and metrics, for example
	// "provider_oauth_grants".
	Name string
	// Label is the HKDF derivation label of the store's key.
	Label string
	// Relation is the schema-qualified table.
	Relation string
	// Key is the primary key column (one column) and KeyType its type
	// (KeyUUID, KeyText or KeyBytea).
	Key     string
	KeyType string
	// Live is an SQL predicate of the rows that still matter, for example
	// "expires_at > now()"; empty means every row. A row it leaves out is
	// neither counted nor re-sealed: it is dead and its store prunes it.
	Live string
	// Columns are the envelope columns. A NULL column is skipped.
	Columns []string
	// KeyIDColumn, when set, is a text column that repeats the kid of the
	// envelope. A re-seal writes it with the envelope, so the two cannot
	// disagree. A table that has it has exactly one envelope column.
	KeyIDColumn string
	// Fields are the SQL expressions AAD reads, selected in this order.
	Fields []string
	// AAD answers the additional data of one envelope column from the
	// scanned Fields (pgx's default Go types: text is string, bigint int64,
	// integer int32, timestamptz time.Time, bytea []byte, NULL nil).
	AAD func(column string, fields []any) ([]byte, error)
}

var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z_][a-z0-9_]*)?$`)

// Validate refuses a table whose SQL names are not plain identifiers: the
// runner builds its statements from them.
func (t Table) Validate() error {
	if t.Name == "" || t.Label == "" || t.AAD == nil || len(t.Columns) == 0 ||
		(t.KeyType != KeyUUID && t.KeyType != KeyText && t.KeyType != KeyBytea) {
		return fmt.Errorf("vaultseal: table %q is incomplete", t.Name)
	}
	names := append([]string{t.Relation, t.Key}, t.Columns...)
	if t.KeyIDColumn != "" {
		if len(t.Columns) != 1 {
			return fmt.Errorf("vaultseal: table %q has a key id column and %d envelope columns, want one", t.Name, len(t.Columns))
		}
		names = append(names, t.KeyIDColumn)
	}
	for _, name := range names {
		if !identifier.MatchString(name) {
			return fmt.Errorf("vaultseal: table %q names %q, which is not an identifier", t.Name, name)
		}
	}
	return nil
}

// ErrField is a field of an unexpected type: the table's Fields and its AAD
// disagree.
var ErrField = errors.New("vaultseal: a field has an unexpected type")

// String reads field i as text; NULL is "".
func String(fields []any, i int) (string, error) {
	if i >= len(fields) {
		return "", ErrField
	}
	switch v := fields[i].(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	default:
		return "", fmt.Errorf("%w: field %d is %T, want text", ErrField, i, fields[i])
	}
}

// Int64 reads field i as an integer of any width.
func Int64(fields []any, i int) (int64, error) {
	if i >= len(fields) {
		return 0, ErrField
	}
	switch v := fields[i].(type) {
	case int64:
		return v, nil
	case int32:
		return int64(v), nil
	case int16:
		return int64(v), nil
	default:
		return 0, fmt.Errorf("%w: field %d is %T, want an integer", ErrField, i, fields[i])
	}
}

// Time reads field i as a timestamptz, in UTC.
func Time(fields []any, i int) (time.Time, error) {
	if i >= len(fields) {
		return time.Time{}, ErrField
	}
	v, ok := fields[i].(time.Time)
	if !ok {
		return time.Time{}, fmt.Errorf("%w: field %d is %T, want a time", ErrField, i, fields[i])
	}
	return v.UTC(), nil
}

// Digest reads field i as a 32-byte bytea.
func Digest(fields []any, i int) ([32]byte, error) {
	var out [32]byte
	if i >= len(fields) {
		return out, ErrField
	}
	v, ok := fields[i].([]byte)
	if !ok || len(v) != len(out) {
		return out, fmt.Errorf("%w: field %d is not a 32-byte digest", ErrField, i)
	}
	copy(out[:], v)
	return out, nil
}

// IDField reads one field of a Table as the value of an id inside additional
// data. A store builds its additional data once, from a reader, so the form
// before the GUID switch (an integer) and the form after it (the GUID as text)
// are the same layout and cannot drift.
type IDField func(fields []any, i int) (any, error)

// IntegerID reads field i as an integer id: the form before the switch.
func IntegerID(fields []any, i int) (any, error) { return Int64(fields, i) }

// GUIDText reads field i as a GUID in its lower-case hyphenated text form: the
// form after the switch. Anything else is refused.
func GUIDText(fields []any, i int) (any, error) {
	text, err := String(fields, i)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(text)
	if err != nil || id.String() != text {
		return nil, fmt.Errorf("%w: field %d is not a GUID", ErrField, i)
	}
	return text, nil
}
