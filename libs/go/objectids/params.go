package objectids

import (
	"crypto/rand"
	"encoding/json"
	"strings"
)

// Param reads the id in an address or a query value. ok is false for anything
// but a canonical GUID that is not the nil GUID: a number, other text, upper
// case, an empty value. A handler answers ok == false exactly as it answers a
// GUID that no object has, so a caller cannot tell a number from an unknown
// GUID (ADR-0068).
//
//	id, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "project_id"))
func Param[T ~[16]byte](s string) (id T, ok bool) {
	b, err := parse(s)
	if err != nil || isNil(b) {
		return id, false
	}
	return T(b), true
}

// OptionalParam is Param for a query value that may be left out. An empty value
// is "not given" (given false, ok true). A value that is not a GUID is given and
// not ok: the handler treats it as an unknown GUID, which a filter answers with
// an empty list, not with an error.
func OptionalParam[T ~[16]byte](s string) (id T, given, ok bool) {
	if s == "" {
		return id, false, true
	}
	id, ok = Param[T](s)
	return id, true, ok
}

// ParamList reads a list of ids from repeated query values, each of which may
// hold several ids separated by commas. Empty pieces are skipped. ok is false
// when any piece is not a GUID.
func ParamList[T ~[16]byte](values ...string) (ids []T, ok bool) {
	ids = []T{}
	for _, v := range values {
		for _, piece := range strings.Split(v, ",") {
			if piece == "" {
				continue
			}
			id, good := Param[T](piece)
			if !good {
				return nil, false
			}
			ids = append(ids, id)
		}
	}
	return ids, true
}

// Ref is an id as it arrives from a caller, in an address, a query or a body:
// it never fails to read. A canonical GUID gives its id; anything else (a number,
// other text, the nil GUID, null, a missing value) gives a Ref whose ID reports
// ok == false, which the handler answers as an unknown GUID. The generated server
// types use Ref for path and query ids, so the generated binder cannot answer 400
// for a number while the same route answers 404 for an unknown GUID.
//
// Ref is an array type, not a struct, on purpose: the binder of the generated server
// takes a struct for an object and reads its fields from the query, and an array for
// a single value.
type Ref[T ~[16]byte] [16]byte

// RefOf wraps an id, for tests and for code that builds a request.
func RefOf[T ~[16]byte](id T) Ref[T] { return Ref[T](id) }

// ID gives the id. ok is false when the caller sent no GUID.
func (r Ref[T]) ID() (id T, ok bool) {
	if isNil(r) {
		return id, false
	}
	return T(r), true
}

// String is the canonical text, or "" when there is no GUID.
func (r Ref[T]) String() string {
	if isNil(r) {
		return ""
	}
	return format(r)
}

// UnmarshalText reads a canonical GUID and never fails.
func (r *Ref[T]) UnmarshalText(text []byte) error {
	id, _ := Param[T](string(text))
	*r = Ref[T](id)
	return nil
}

// Bind is the hook of the generated server's binder (runtime.Binder); it is
// UnmarshalText for a string.
func (r *Ref[T]) Bind(src string) error { return r.UnmarshalText([]byte(src)) }

// MarshalText writes the canonical text, or nothing for no GUID.
func (r Ref[T]) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// UnmarshalJSON reads a JSON string with a canonical GUID. Any other JSON value
// gives a Ref with no GUID, without an error.
func (r *Ref[T]) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		*r = Ref[T]{}
		return nil
	}
	return r.UnmarshalText([]byte(s))
}

// MarshalJSON writes the GUID as a string, or null for no GUID.
func (r Ref[T]) MarshalJSON() ([]byte, error) {
	if isNil(r) {
		return []byte("null"), nil
	}
	return json.Marshal(format(r))
}

// New returns a random id (a version 4 GUID). Servers let the database choose
// the id of a new object (gen_random_uuid()); this is for the few places that
// must know an id before the insert, and for tests.
func New[T ~[16]byte]() T {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("objectids: no random bytes: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return T(b)
}

// V4FromTestNumber is FromTestNumber for an id that must be a valid version 4
// GUID, as a hash chain or a signature check wants: the same digits at the end,
// the version and variant bits set. 42 is 00000000-0000-4000-8000-000000000042.
// Production code never calls it.
func V4FromTestNumber[T ~[16]byte](n uint64) T {
	b := fromTestNumber(n)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return T(b)
}

// FromTestNumber is the typed form of the per-type <Type>FromTestNumber, for
// generic test helpers: FromTestNumber[objectids.ToolkitID](7).
func FromTestNumber[T ~[16]byte](n uint64) T { return T(fromTestNumber(n)) }

// Text is the canonical text of any id type, for code that is generic over them.
func Text[T ~[16]byte](id T) string { return format(id) }

// Compare orders two ids of the same type by the bytes of the GUID.
func Compare[T ~[16]byte](a, b T) int { return compare(a, b) }

// Strings gives the canonical text of each id.
func Strings[T ~[16]byte](ids []T) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = format(id)
	}
	return out
}

// ParseList reads canonical texts into ids. The first text that is not a
// canonical, non-nil GUID is an error.
func ParseList[T ~[16]byte](texts []string) ([]T, error) {
	out := make([]T, 0, len(texts))
	for _, s := range texts {
		id, ok := Param[T](s)
		if !ok {
			return nil, ErrNotGUID
		}
		out = append(out, id)
	}
	return out, nil
}
