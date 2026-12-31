package objcrypt

import (
	"bytes"
	"errors"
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
