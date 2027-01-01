package objcrypt

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// The numbers 10 to 12 are taken by other changes: no class of this package may
// use one, and nothing may write an object with one.
func TestClassesTenToTwelveAreReserved(t *testing.T) {
	for class := range classNames {
		if class.Reserved() {
			t.Errorf("class %d (%s) uses a reserved number", uint16(class), class)
		}
	}
	key := testKey(t, projectA, 1, 7)
	for _, class := range []DataClass{10, 11, 12} {
		if !class.Reserved() || class.Valid() {
			t.Errorf("class %d: reserved %v, valid %v; want reserved and not valid", class, class.Reserved(), class.Valid())
		}
		if _, err := NewWriter(&bytes.Buffer{}, key, class); !errors.Is(err, ErrInvalidClass) {
			t.Errorf("a writer for the reserved class %d answered %v, want ErrInvalidClass", class, err)
		}
	}
	for _, class := range []DataClass{9, 13, ClassOther} {
		if class.Reserved() {
			t.Errorf("class %d is not reserved", class)
		}
	}
}

// Destroy clears the data key: the object opens nothing afterwards, and the key
// bytes are gone from the struct.
func TestDestroyClearsTheDataKey(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	stored := seal(t, key, ClassArtifacts, bytes.Repeat([]byte("a"), 100))
	object, err := open(stored, key)
	if err != nil {
		t.Fatal(err)
	}
	dataKey := object.dataKey
	if len(dataKey) == 0 {
		t.Fatal("the object holds no data key")
	}
	object.Destroy()
	for _, b := range dataKey {
		if b != 0 {
			t.Fatal("the data key is not cleared")
		}
	}
	if _, err := object.NewReader(bytes.NewReader(stored[HeaderSize:])); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("NewReader after Destroy: %v, want ErrInvalidKey", err)
	}
	span, err := SpanOf(int64(len(stored)), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(object.NewRangeReader(bytes.NewReader(stored[span.Offset:]), span)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("a range read after Destroy: %v, want ErrInvalidKey", err)
	}
}
