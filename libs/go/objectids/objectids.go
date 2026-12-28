// Package objectids holds one Go type for the id of each object that is a GUID
// (epic #4459, ADR-0068): ProjectID, ConversationID (a chat), ApplicationID (an
// agent or a pipeline), ApplicationVersionID, ToolkitID, SkillID,
// SkillVersionID and AgentTeamID. The objects of epic #4672 follow: UserID,
// RoleID, MessageID, ParticipantID, ConfigurationID, ReleaseID, ListingID,
// BucketID, NotificationID and FolderID. A handler parses an id once, at the
// edge, into its type. From there on the id is passed, stored and compared as
// that type, and two kinds of id cannot be mixed up: a ToolkitID does not
// compile where a ProjectID is wanted.
//
// The long tail of objects (an evaluation run, a tag, a rule, a trigger) has no
// type of its own: it uses ObjectID, and the column or the field next to it
// tells the kind. An id that is a sequence or a count stays a number.
//
// # The design
//
// Each type is a defined type over [16]byte, the bytes of a UUID:
// `type ProjectID [16]byte`. It converts to and from uuid.UUID with a plain
// conversion, and needs no dependency here.
//
//   - Zero value. The nil GUID, which is "no object": IsZero is true and Valid
//     is false. A field that may be absent is empty text on the wire and in
//     JSON, never the nil GUID text.
//   - Text. Only the canonical form is read and written: 36 characters, lower
//     case, dashes at 8, 13, 18 and 23. Upper case, braces, no dashes, spaces
//     and the old number are refused exactly like an unknown id. Parse<Type>
//     returns an error for them. It accepts the nil GUID, so the caller asks
//     Valid, as handlers do.
//   - JSON. A quoted canonical string. A number, other text and the nil GUID
//     are refused by UnmarshalJSON; null changes nothing. The same holds for
//     UnmarshalText, so a GUID works as a map key and in a query value.
//   - Database. pgx writes and reads a uuid column and a uuid[] column through
//     UUIDValue and ScanUUID, in the binary form; database/sql uses Value and
//     Scan. The zero value is written as the nil GUID, which is how the switch
//     stores "no object" in a column that cannot be NULL. A column that may be
//     NULL is a pointer (*ProjectID): nil is NULL, and pgx scans NULL to nil.
//     NULL read into a plain id is an error, never a silent zero.
//   - Edges. An id in an address or a query value is read with Param, which
//     says "not a GUID" for a number exactly as for a GUID nobody has: the handler
//     answers both the same way. Ref is the same rule as a type, which the
//     generated server types use so that the generated binder cannot answer
//     differently for a number.
//   - Logging and text. String gives the canonical text, and %s, %v and
//     log/slog print it. An id is never a metric label.
//   - Comparison. == works, and so does use as a map key or in a set. Compare
//     orders by the bytes of the GUID, which is not the order of creation: a
//     list that must be in time order sorts by its time and uses the GUID only
//     to break ties.
//   - Digests, signatures and cache keys that contain an id use String, the one
//     canonical text, and the Rust side writes the same text.
//
// ObjectID is the id of an object whose kind a column next to it tells (a pin, a
// mapping, an entity reference). Use the typed ids wherever the kind is known.
//
// <Type>FromTestNumber builds a fixed id from a small number for tests and
// fixtures; V4FromTestNumber builds one that is a valid version 4 GUID. Production
// code never calls them. The id types are written by gen.go ("go generate").
package objectids

//go:generate go run gen.go

import (
	"errors"
	"fmt"
	"strconv"
)

// ErrNotGUID is returned when text is not a canonical GUID.
var ErrNotGUID = errors.New("not a canonical GUID")

// errNull is returned when a database NULL is read into an id that is not a pointer.
var errNull = errors.New("objectids: NULL read into an id; scan into a pointer for a column that may be NULL")

const hexDigits = "0123456789abcdef"

func format(b [16]byte) string {
	var out [36]byte
	j := 0
	for i, v := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out[j] = '-'
			j++
		}
		out[j] = hexDigits[v>>4]
		out[j+1] = hexDigits[v&0x0f]
		j += 2
	}
	return string(out[:])
}

func hexValue(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

// parse reads the canonical form only.
func parse(s string) ([16]byte, error) {
	var b [16]byte
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return b, ErrNotGUID
	}
	j := 0
	for i := 0; i < 36; {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			i++
			continue
		}
		hi, ok1 := hexValue(s[i])
		lo, ok2 := hexValue(s[i+1])
		if !ok1 || !ok2 {
			return [16]byte{}, ErrNotGUID
		}
		b[j] = hi<<4 | lo
		j++
		i += 2
	}
	return b, nil
}

// fromTestNumber puts the decimal digits of n at the end: 42 is
// 00000000-0000-0000-0000-000000000042.
func fromTestNumber(n uint64) [16]byte {
	d := fmt.Sprintf("%032d", n)
	b, _ := parse(d[0:8] + "-" + d[8:12] + "-" + d[12:16] + "-" + d[16:20] + "-" + d[20:32])
	return b
}

func compare(a, b [16]byte) int {
	for i := range a {
		switch {
		case a[i] < b[i]:
			return -1
		case a[i] > b[i]:
			return 1
		}
	}
	return 0
}

func isNil(b [16]byte) bool { return b == [16]byte{} }

func parseJSON(data []byte) ([16]byte, bool, error) {
	if string(data) == "null" {
		return [16]byte{}, false, nil
	}
	s, err := strconv.Unquote(string(data))
	if err != nil || len(data) == 0 || data[0] != '"' {
		return [16]byte{}, false, errors.New("an object id must be a JSON string with a canonical GUID")
	}
	b, err := parse(s)
	if err != nil {
		return [16]byte{}, false, err
	}
	if isNil(b) {
		return [16]byte{}, false, errors.New("an object id must not be the nil GUID")
	}
	return b, true, nil
}

func parseText(text []byte) ([16]byte, error) {
	b, err := parse(string(text))
	if err != nil {
		return b, err
	}
	if isNil(b) {
		return [16]byte{}, errors.New("an object id must not be the nil GUID")
	}
	return b, nil
}

func scan(src any) ([16]byte, error) {
	switch v := src.(type) {
	case string:
		return parse(v)
	case []byte:
		if len(v) == 16 {
			var b [16]byte
			copy(b[:], v)
			return b, nil
		}
		return parse(string(v))
	case [16]byte:
		return v, nil
	}
	return [16]byte{}, fmt.Errorf("objectids: cannot read a %T as an object id", src)
}
