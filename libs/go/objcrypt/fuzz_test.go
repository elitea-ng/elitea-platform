package objcrypt

import (
	"bytes"
	"errors"
	"testing"
)

// `go test` runs the seeds. The CI step "Fuzz the object encryption format"
// (.github/workflows/ci-go.yml) runs each target for a short time.

// FuzzRange seals an object, changes it or not, and reads a range with the range
// reader and the whole with the sequential reader. An unchanged object gives
// exactly its bytes. A changed one gives an error, or bytes that are the bytes of
// the object: never anything else.
func FuzzRange(f *testing.F) {
	last := uint32(firstSegmentPlaintext + segmentPlaintext)
	f.Add(uint32(0), uint32(0), uint32(0), uint32(0), byte(0), uint32(0))
	f.Add(uint32(100), uint32(10), uint32(20), uint32(0), byte(0), uint32(0))
	f.Add(uint32(firstSegmentPlaintext), uint32(0), uint32(firstSegmentPlaintext), uint32(70), byte(1), uint32(0))
	f.Add(last, uint32(firstSegmentPlaintext-1), uint32(2), uint32(SegmentSize+3), byte(0x80), uint32(0))
	f.Add(last+1, uint32(0), last+1, uint32(0), byte(0), uint32(tagSize+1))
	key := testKey(f, projectA, 1, 7)
	f.Fuzz(func(t *testing.T, size, offset, length, at uint32, mask byte, cut uint32) {
		plain := plaintext(int(size % (3 * SegmentSize)))
		stored := seal(t, key, ClassArtifacts, plain)
		changed := bytes.Clone(stored)
		changed[int(at)%len(changed)] ^= mask
		changed = changed[:len(changed)-int(cut)%(len(changed)+1)]
		same := bytes.Equal(changed, stored)

		from := int(offset) % (len(plain) + 1)
		to := from + int(length)%(len(plain)-from+1)
		got, err := readRange(changed, key, int64(from), int64(to-from))
		if same && (err != nil || len(got) != to-from) {
			t.Fatalf("range %d-%d of %d: %d bytes, %v", from, to, len(plain), len(got), err)
		}
		if !bytes.HasPrefix(plain[from:to], got) || (err == nil && len(got) != to-from) {
			t.Fatalf("range %d-%d of a changed object: %d bytes that are not of the object, %v", from, to, len(got), err)
		}

		got, err = readAll(changed, key)
		if same != (err == nil) {
			t.Fatalf("the whole object: same %t, %v", same, err)
		}
		if !bytes.HasPrefix(plain, got) || (same && len(got) != len(plain)) {
			t.Fatalf("the whole object: %d bytes that are not of the object", len(got))
		}
	})
}

// FuzzParseHeader reads arbitrary bytes as an object: no panic, only typed
// errors, and no object opens that the key did not seal.
func FuzzParseHeader(f *testing.F) {
	key := testKey(f, projectA, 1, 7)
	// A fixed object: the processes of a fuzz run must agree on it.
	stored := goldenObject(f)
	f.Add([]byte(nil))
	f.Add([]byte("ELOE"))
	f.Add(stored)
	f.Add(stored[:HeaderSize])
	f.Fuzz(func(t *testing.T, in []byte) {
		header, err := ParseHeader(in)
		if err != nil {
			if !errors.Is(err, ErrNotEncrypted) && !errors.Is(err, ErrMalformedHeader) && !errors.Is(err, ErrUnsupported) {
				t.Fatalf("an error without a type: %v", err)
			}
			return
		}
		if !bytes.Equal(header.Bytes(), in[:HeaderSize]) {
			t.Fatal("the header does not read back")
		}
		if _, err := Open(header, key, projectA, ClassArtifacts); err == nil && !bytes.Equal(in[:EnvelopeSize], stored[:EnvelopeSize]) {
			t.Fatal("a changed envelope opens")
		}
	})
}
