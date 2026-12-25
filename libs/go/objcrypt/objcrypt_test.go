package objcrypt

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/iotest"

	aeadsubtle "github.com/tink-crypto/tink-go/v2/aead/subtle"
	streamsubtle "github.com/tink-crypto/tink-go/v2/streamingaead/subtle"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

var (
	projectA = objectids.V4FromTestNumber[objectids.ProjectID](1)
	projectB = objectids.V4FromTestNumber[objectids.ProjectID](2)
)

// sizes is 0 bytes, one byte, both sides of the first three segment boundaries,
// and an object of many segments.
func sizes() []int {
	out := []int{0, 1}
	for k := range 3 {
		end := firstSegmentPlaintext + k*segmentPlaintext
		out = append(out, end-1, end, end+1)
	}
	return append(out, 1<<20+12345)
}

func plaintext(n int) []byte {
	out := make([]byte, n)
	r := rand.New(rand.NewPCG(1, uint64(n)))
	for i := range out {
		out[i] = byte(r.Uint32())
	}
	return out
}

func keyBytes(seed byte) []byte { return bytes.Repeat([]byte{seed}, KeySize) }

func testKey(t testing.TB, project objectids.ProjectID, version uint32, seed byte) *ProjectKey {
	t.Helper()
	key, err := NewProjectKey(KeyRef{Project: project, Version: version}, keyBytes(seed))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func seal(t testing.TB, key *ProjectKey, class DataClass, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(&out, key, class)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func open(stored []byte, key *ProjectKey) (*Object, error) {
	header, err := ParseHeader(stored)
	if err != nil {
		return nil, err
	}
	return Open(header, key, projectA, ClassArtifacts)
}

// readAll reads the whole object with the sequential reader.
func readAll(stored []byte, key *ProjectKey) ([]byte, error) {
	object, err := open(stored, key)
	if err != nil {
		return nil, err
	}
	r, err := object.NewReader(bytes.NewReader(stored[HeaderSize:]))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// readRange reads a range with the range reader.
func readRange(stored []byte, key *ProjectKey, offset, length int64) ([]byte, error) {
	span, err := SpanOf(int64(len(stored)), offset, length)
	if err != nil {
		return nil, err
	}
	object, err := open(stored, key)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(object.NewRangeReader(bytes.NewReader(stored[span.Offset:span.Offset+span.Length]), span))
}

// readWholeAsRange reads the whole object with the range reader.
func readWholeAsRange(stored []byte, key *ProjectKey) ([]byte, error) {
	length, err := PlaintextLength(int64(len(stored)))
	if err != nil {
		return nil, err
	}
	return readRange(stored, key, 0, length)
}

var readers = map[string]func([]byte, *ProjectKey) ([]byte, error){
	"sequential": readAll,
	"range":      readWholeAsRange,
}

func TestRoundTripAndLengths(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	for _, n := range sizes() {
		plain := plaintext(n)
		stored := seal(t, key, ClassArtifacts, plain)
		if got, err := StoredLength(int64(n)); err != nil || got != int64(len(stored)) {
			t.Errorf("%d bytes: StoredLength = %d, %v; the object has %d", n, got, err, len(stored))
		}
		if got, err := PlaintextLength(int64(len(stored))); err != nil || got != int64(n) {
			t.Errorf("%d bytes: PlaintextLength = %d, %v", n, got, err)
		}
		for name, read := range readers {
			got, err := read(stored, key)
			if err != nil || !bytes.Equal(got, plain) {
				t.Errorf("%d bytes, %s: %d bytes, %v", n, name, len(got), err)
			}
		}
		if n > 16 && bytes.Contains(stored, plain[:16]) {
			t.Errorf("%d bytes: the object holds plaintext", n)
		}
	}
}

// The writer takes any split of the plaintext, and the length need not be known.
func TestSmallWritesAndReads(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	plain := plaintext(firstSegmentPlaintext + segmentPlaintext + 5)
	var out bytes.Buffer
	w, err := NewWriter(&out, key, ClassArtifacts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyBuffer(struct{ io.Writer }{w}, struct{ io.Reader }{bytes.NewReader(plain)}, make([]byte, 777)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("a second Close: %v", err)
	}
	if _, err := w.Write([]byte{1}); !errors.Is(err, ErrClosed) {
		t.Fatalf("write after close: %v", err)
	}
	stored := out.Bytes()
	object, err := open(stored, key)
	if err != nil {
		t.Fatal(err)
	}
	sequential, err := object.NewReader(iotest.HalfReader(bytes.NewReader(stored[HeaderSize:])))
	if err != nil {
		t.Fatal(err)
	}
	span, err := SpanOf(int64(len(stored)), 0, int64(len(plain)))
	if err != nil {
		t.Fatal(err)
	}
	ranged := object.NewRangeReader(iotest.HalfReader(bytes.NewReader(stored[HeaderSize:])), span)
	for name, r := range map[string]io.Reader{"sequential": sequential, "range": ranged} {
		got, err := io.ReadAll(iotest.OneByteReader(r))
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
	}
}

// tinkStream is Tink with the documented parameters, built without the code of
// this package.
func tinkStream(t *testing.T, dataKey []byte) *streamsubtle.AESGCMHKDF {
	t.Helper()
	stream, err := streamsubtle.NewAESGCMHKDF(dataKey, "SHA256", 32, 65536, 128)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func tinkAEAD(t *testing.T, key []byte) *aeadsubtle.AESGCM {
	t.Helper()
	aead, err := aeadsubtle.NewAESGCM(key)
	if err != nil {
		t.Fatal(err)
	}
	return aead
}

func TestTinkOpensWhatWeWrite(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	for _, n := range sizes() {
		plain := plaintext(n)
		stored := seal(t, key, ClassArtifacts, plain)
		aad := append(bytes.Clone(stored[:28]), stored[88:128]...)
		dataKey, err := tinkAEAD(t, keyBytes(7)).Decrypt(stored[28:88], aad)
		if err != nil {
			t.Fatal(err)
		}
		r, err := tinkStream(t, dataKey).NewDecryptingReader(bytes.NewReader(stored[128:]), stored[:128])
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%d bytes: %d bytes, %v", n, len(got), err)
		}
	}
}

func TestWeOpenWhatTinkWrites(t *testing.T) {
	key := testKey(t, projectA, 3, 7)
	for _, n := range sizes() {
		plain := plaintext(n)
		// The envelope by hand: magic, version 1, algorithm 1, class 1, key
		// version 3, project, wrapped data key, zeros.
		envelope := append([]byte("ELOE\x01\x01\x00\x01\x00\x00\x00\x03"), projectA[:]...)
		dataKey := keyBytes(42)
		wrapped, err := tinkAEAD(t, keyBytes(7)).Encrypt(dataKey, append(bytes.Clone(envelope), make([]byte, 40)...))
		if err != nil {
			t.Fatal(err)
		}
		envelope = append(append(envelope, wrapped...), make([]byte, 40)...)
		stored := bytes.NewBuffer(bytes.Clone(envelope))
		w, err := tinkStream(t, dataKey).NewEncryptingWriter(stored, envelope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(plain); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		for name, read := range readers {
			got, err := read(stored.Bytes(), key)
			if err != nil || !bytes.Equal(got, plain) {
				t.Errorf("%d bytes, %s: %d bytes, %v", n, name, len(got), err)
			}
		}
	}
}

func TestEveryRangeAroundEveryBoundary(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	for _, n := range []int{0, 1, firstSegmentPlaintext, firstSegmentPlaintext + 1, firstSegmentPlaintext + 2*segmentPlaintext + 9} {
		plain := plaintext(n)
		stored := seal(t, key, ClassArtifacts, plain)
		points := map[int]bool{0: true, n: true}
		for _, at := range []int{1, firstSegmentPlaintext, firstSegmentPlaintext + segmentPlaintext, firstSegmentPlaintext + 2*segmentPlaintext, n} {
			for _, p := range []int{at - 1, at, at + 1} {
				if p >= 0 && p <= n {
					points[p] = true
				}
			}
		}
		for from := range points {
			for to := range points {
				if to < from {
					continue
				}
				got, err := readRange(stored, key, int64(from), int64(to-from))
				if err != nil || !bytes.Equal(got, plain[from:to]) {
					t.Errorf("%d bytes, range %d-%d: %d bytes, %v", n, from, to, len(got), err)
				}
			}
		}
	}
}

// A range fetches only the segments that hold it.
func TestSpanNamesWholeSegments(t *testing.T) {
	stored, err := StoredLength(4 * segmentPlaintext)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ offset, length, from, to int64 }{
		{0, 1, HeaderSize, SegmentSize},
		{0, firstSegmentPlaintext + 1, HeaderSize, 2 * SegmentSize},
		{firstSegmentPlaintext, 1, SegmentSize, 2 * SegmentSize},
		{firstSegmentPlaintext + segmentPlaintext - 1, 2, SegmentSize, 3 * SegmentSize},
		{4*segmentPlaintext - 1, 1, 4 * SegmentSize, stored},
	} {
		span, err := SpanOf(stored, c.offset, c.length)
		if err != nil || span.Offset != c.from || span.Offset+span.Length != c.to {
			t.Errorf("range %d+%d: stored %d-%d, %v; want %d-%d", c.offset, c.length, span.Offset, span.Offset+span.Length, err, c.from, c.to)
		}
	}
}

func TestSpanRefusesARangeOutsideTheObject(t *testing.T) {
	stored, _ := StoredLength(10)
	const maxInt = 1<<63 - 1
	for _, c := range [][2]int64{{-1, 1}, {0, -1}, {0, 11}, {10, 1}, {11, 0}, {5, maxInt}, {maxInt, maxInt}} {
		if _, err := SpanOf(stored, c[0], c[1]); !errors.Is(err, ErrRange) {
			t.Errorf("range %v: %v", c, err)
		}
	}
	if _, err := new(Object).NewRangeReader(strings.NewReader(""), Span{}).Read(make([]byte, 1)); !errors.Is(err, ErrRange) {
		t.Errorf("a zero span: %v", err)
	}
}

func TestLengthsThatNoWriterMakes(t *testing.T) {
	for _, stored := range []int64{-1, 0, HeaderSize, HeaderSize + tagSize - 1, SegmentSize + 1, SegmentSize + tagSize, 3*SegmentSize + 7} {
		if n, err := PlaintextLength(stored); !errors.Is(err, ErrCorrupt) {
			t.Errorf("stored %d: %d, %v", stored, n, err)
		}
	}
	if n, err := StoredLength(MaxPlaintextLength); err != nil || n != maxSegments*SegmentSize {
		t.Errorf("the longest object: %d, %v", n, err)
	}
	if n, err := PlaintextLength(maxSegments * SegmentSize); err != nil || n != MaxPlaintextLength {
		t.Errorf("the longest object: %d, %v", n, err)
	}
	if _, err := StoredLength(MaxPlaintextLength + 1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte too long: %v", err)
	}
	if _, err := PlaintextLength(maxSegments*SegmentSize + 100); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one segment too many: %v", err)
	}
	if _, err := StoredLength(-1); !errors.Is(err, ErrRange) {
		t.Errorf("a negative length: %v", err)
	}
}

// requireRefused reads a changed object with both readers. Each must fail, and
// each byte that it gave before must be a byte of the real object.
func requireRefused(t *testing.T, what string, stored []byte, key *ProjectKey, plain []byte) {
	t.Helper()
	for name, read := range readers {
		got, err := read(stored, key)
		if err == nil {
			t.Errorf("%s, %s: the reader accepts it", what, name)
		}
		if !bytes.HasPrefix(plain, got) {
			t.Errorf("%s, %s: the reader gave bytes that are not of the object", what, name)
		}
	}
}

func TestTruncationIsRefused(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	for _, n := range sizes() {
		plain := plaintext(n)
		stored := seal(t, key, ClassArtifacts, plain)
		cuts := []int{len(stored) - 1, len(stored) - tagSize, HeaderSize + tagSize, HeaderSize, EnvelopeSize, 5, 4, 3, 0}
		for at := SegmentSize; at < len(stored); at += SegmentSize {
			cuts = append(cuts, at-1, at, at+1, at+tagSize, at+tagSize+1)
		}
		for _, cut := range cuts {
			if cut < len(stored) {
				requireRefused(t, fmt.Sprintf("%d bytes cut at %d", n, cut), stored[:cut], key, plain)
			}
		}
	}
}

// The length formula of an object that was cut at a segment boundary gives a
// plausible length. A range before the cut is authentic; the new end is not.
func TestARangeAtTheEndOfAShortenedObjectIsRefused(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	plain := plaintext(firstSegmentPlaintext + 3*segmentPlaintext)
	cut := seal(t, key, ClassArtifacts, plain)[:2*SegmentSize]
	if got, err := readRange(cut, key, 0, 100); err != nil || !bytes.Equal(got, plain[:100]) {
		t.Fatalf("a range in a segment that is not the end: %d bytes, %v", len(got), err)
	}
	if got, err := readRange(cut, key, firstSegmentPlaintext+segmentPlaintext-1, 1); !errors.Is(err, ErrCorrupt) || len(got) != 0 {
		t.Fatalf("the last byte of the shortened object: %d bytes, %v", len(got), err)
	}
}

func TestExtraBytesAreRefused(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	for _, n := range sizes() {
		plain := plaintext(n)
		stored := seal(t, key, ClassArtifacts, plain)
		requireRefused(t, "one byte more", append(bytes.Clone(stored), 0), key, plain)
		requireRefused(t, "a segment more", append(bytes.Clone(stored), make([]byte, SegmentSize)...), key, plain)
	}
}

func TestReorderedSegmentsAreRefused(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	plain := plaintext(firstSegmentPlaintext + 4*segmentPlaintext)
	stored := seal(t, key, ClassArtifacts, plain)
	segment := func(b []byte, k int) []byte { return b[k*SegmentSize : (k+1)*SegmentSize] }

	swapped := bytes.Clone(stored)
	copy(segment(swapped, 1), segment(stored, 2))
	copy(segment(swapped, 2), segment(stored, 1))
	requireRefused(t, "two segments changed places", swapped, key, plain)

	repeated := bytes.Clone(stored)
	copy(segment(repeated, 2), segment(stored, 1))
	requireRefused(t, "a segment twice", repeated, key, plain)

	removed := append(bytes.Clone(stored[:SegmentSize]), stored[2*SegmentSize:]...)
	requireRefused(t, "a segment removed", removed, key, plain)

	lastFirst := bytes.Clone(stored)
	copy(segment(lastFirst, 3), segment(stored, 4))
	copy(segment(lastFirst, 4), segment(stored, 3))
	requireRefused(t, "the last segment earlier", lastFirst, key, plain)

	other := seal(t, key, ClassArtifacts, plain)
	mixed := bytes.Clone(stored)
	copy(segment(mixed, 1), segment(other, 1))
	requireRefused(t, "a segment of another object", mixed, key, plain)
}

func TestEveryChangedHeaderByteIsRefused(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	plain := plaintext(100)
	stored := seal(t, key, ClassArtifacts, plain)
	for i := range HeaderSize {
		for bit := range 8 {
			changed := bytes.Clone(stored)
			changed[i] ^= 1 << bit
			for name, read := range readers {
				if got, err := read(changed, key); err == nil || len(got) != 0 {
					t.Errorf("byte %d, bit %d, %s: %d bytes, %v", i, bit, name, len(got), err)
				}
			}
		}
	}
}

// Every envelope byte is authenticated twice, by the wrap of the data key and by
// the segments. This test takes the first check away: the data key is right, and
// the segments alone must refuse a changed envelope.
func TestTheSegmentsAuthenticateTheEnvelope(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	stored := seal(t, key, ClassArtifacts, plaintext(100))
	object, err := open(stored, key)
	if err != nil {
		t.Fatal(err)
	}
	for i := range EnvelopeSize {
		envelope := bytes.Clone(stored[:EnvelopeSize])
		envelope[i] ^= 1
		r, err := tinkStream(t, object.dataKey).NewDecryptingReader(bytes.NewReader(stored[EnvelopeSize:]), envelope)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(r); err == nil || len(got) != 0 {
			t.Errorf("byte %d: %d bytes, %v", i, len(got), err)
		}
	}
}

func TestEveryChangedStoredByteIsRefused(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	plain := plaintext(40)
	stored := seal(t, key, ClassArtifacts, plain)
	for i := HeaderSize; i < len(stored); i++ {
		changed := bytes.Clone(stored)
		changed[i] ^= 0x80
		for name, read := range readers {
			if got, err := read(changed, key); !errors.Is(err, ErrCorrupt) || len(got) != 0 {
				t.Errorf("byte %d, %s: %d bytes, %v", i, name, len(got), err)
			}
		}
	}
}

func TestOpenRefusesTheWrongProjectClassAndVersion(t *testing.T) {
	right := testKey(t, projectA, 1, 7)
	stored := seal(t, right, ClassArtifacts, plaintext(100))
	header, err := ParseHeader(stored)
	if err != nil {
		t.Fatal(err)
	}
	if ref := header.KeyRef(); ref != right.Ref() || header.Class() != ClassArtifacts {
		t.Fatalf("the header names %v, %v", ref, header.Class())
	}
	for _, c := range []struct {
		name    string
		key     *ProjectKey
		project objectids.ProjectID
		class   DataClass
		want    error
	}{
		{"the caller is authorised for another project", right, projectB, ClassArtifacts, ErrProjectMismatch},
		{"the key of another project", testKey(t, projectB, 1, 7), projectA, ClassArtifacts, ErrProjectMismatch},
		{"project and key agree with each other only", testKey(t, projectB, 1, 7), projectB, ClassArtifacts, ErrProjectMismatch},
		{"another data class", right, projectA, ClassRunEvidence, ErrClassMismatch},
		{"another key version", testKey(t, projectA, 2, 7), projectA, ClassArtifacts, ErrKeyVersionMismatch},
		{"other key bytes", testKey(t, projectA, 1, 8), projectA, ClassArtifacts, ErrCorrupt},
	} {
		if object, err := Open(header, c.key, c.project, c.class); !errors.Is(err, c.want) || object != nil {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

// An envelope that was edited to name the project, class or version that the
// caller asks for passes the comparison and fails in the unwrap.
func TestAnEditedEnvelopeDoesNotOpen(t *testing.T) {
	keyA := testKey(t, projectA, 1, 7)
	stored := seal(t, keyA, ClassArtifacts, plaintext(100))
	for _, c := range []struct {
		name  string
		edit  func(b []byte)
		key   *ProjectKey
		class DataClass
	}{
		{"project", func(b []byte) { copy(b[offProject:], projectB[:]) }, testKey(t, projectB, 1, 7), ClassArtifacts},
		{"class", func(b []byte) { b[offClass+1] = byte(ClassRunEvidence) }, keyA, ClassRunEvidence},
		{"version", func(b []byte) { b[offKeyVersion+3] = 2 }, testKey(t, projectA, 2, 7), ClassArtifacts},
	} {
		changed := bytes.Clone(stored)
		c.edit(changed)
		header, err := ParseHeader(changed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Open(header, c.key, c.key.Ref().Project, c.class); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestParseHeaderErrors(t *testing.T) {
	stored := seal(t, testKey(t, projectA, 1, 7), ClassArtifacts, nil)
	edit := func(at int, value ...byte) []byte {
		b := bytes.Clone(stored)
		copy(b[at:], value)
		return b
	}
	for _, c := range []struct {
		name string
		in   []byte
		want error
	}{
		{"nothing", nil, ErrNotEncrypted},
		{"three bytes", stored[:3], ErrNotEncrypted},
		{"plaintext", []byte("%PDF-1.7 and more"), ErrNotEncrypted},
		{"only the magic", stored[:4], ErrMalformedHeader},
		{"one byte short", stored[:HeaderSize-1], ErrMalformedHeader},
		{"a text that starts with the magic", []byte("ELOE is a name"), ErrUnsupported},
		{"another version", edit(offVersion, 2), ErrUnsupported},
		{"another algorithm", edit(offAlgorithm, 0), ErrUnsupported},
		{"no class", edit(offClass, 0, 0), ErrMalformedHeader},
		{"no key version", edit(offKeyVersion, 0, 0, 0, 0), ErrMalformedHeader},
		{"a key version above the limit", edit(offKeyVersion, 0x80), ErrMalformedHeader},
		{"no project", edit(offProject, make([]byte, 16)...), ErrMalformedHeader},
		{"a reserved byte", edit(EnvelopeSize-1, 1), ErrMalformedHeader},
		{"another stream header length", edit(EnvelopeSize, 39), ErrMalformedHeader},
	} {
		if _, err := ParseHeader(c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	header, err := ParseHeader(stored)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseHeader(header.Bytes())
	if err != nil || again != header {
		t.Fatalf("a cached header does not read back: %v", err)
	}
}

// golden is the object "hello, object" under the key 07..07, project 1, version
// 1, class artifacts. It pins the format: it must open for ever.
const golden = `
454c4f450101000100000001000000000000400080000000000000019ba840c1
fb45a59bb9d3da028cf47e9e8a61a8d8c7858e1b9dc6bfd0aca08f2ba27562f6
ed25d489dd66f4219aa62ab751b37114964aa2f100e85bbe0000000000000000
0000000000000000000000000000000000000000000000000000000000000000
286de1ba97433b6cfee6cbc55048c356270096a293cb4ebe4b9cd027fbeb4ccd
6011e129b149aad9b85960838a9fe8d95395ee4b86345d778c6458660e0a04d8
53f58c3e76
`

func goldenObject(t testing.TB) []byte {
	t.Helper()
	stored, err := hex.DecodeString(strings.Join(strings.Fields(golden), ""))
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestGoldenObjectOpens(t *testing.T) {
	stored := goldenObject(t)
	for name, read := range readers {
		got, err := read(stored, testKey(t, projectA, 1, 7))
		if err != nil || string(got) != "hello, object" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

func TestEveryObjectHasItsOwnKeyAndSalt(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	a, b := seal(t, key, ClassArtifacts, []byte("same")), seal(t, key, ClassArtifacts, []byte("same"))
	if bytes.Equal(a[offWrapped:offZeros], b[offWrapped:offZeros]) || bytes.Equal(a[EnvelopeSize:], b[EnvelopeSize:]) {
		t.Fatal("two objects share a data key, a salt or their ciphertext")
	}
}

// failAfter fails after n bytes.
type failAfter struct {
	n   int
	err error
}

func (f *failAfter) Write(p []byte) (int, error) {
	if len(p) > f.n {
		return 0, f.err
	}
	f.n -= len(p)
	return len(p), nil
}

func TestAFailedWriteNeverGetsAnEnd(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	lost := errors.New("storage is gone")
	for _, n := range []int{0, EnvelopeSize} {
		if _, err := NewWriter(&failAfter{n: n, err: lost}, key, ClassArtifacts); !errors.Is(err, lost) {
			t.Errorf("the header fails after %d bytes: %v", n, err)
		}
	}
	dst := &failAfter{n: SegmentSize, err: lost}
	w, err := NewWriter(dst, key, ClassArtifacts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plaintext(3 * SegmentSize)); !errors.Is(err, lost) {
		t.Fatalf("write: %v", err)
	}
	dst.n = 1 << 20 // the storage works again
	if _, err := w.Write([]byte{1}); !errors.Is(err, lost) {
		t.Fatalf("a later write: %v", err)
	}
	if err := w.Close(); !errors.Is(err, lost) || dst.n != 1<<20 {
		t.Fatalf("close after a failed write: %v, %d bytes written", err, 1<<20-dst.n)
	}
}

// A lost connection is not a changed object: the error keeps its cause.
func TestAStorageErrorIsNotCorruption(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	stored := seal(t, key, ClassArtifacts, plaintext(3*SegmentSize))
	object, err := open(stored, key)
	if err != nil {
		t.Fatal(err)
	}
	span, err := SpanOf(int64(len(stored)), 0, 3*SegmentSize)
	if err != nil {
		t.Fatal(err)
	}
	for _, cause := range []error{io.ErrUnexpectedEOF, errors.New("reset")} {
		source := func() io.Reader {
			return io.MultiReader(bytes.NewReader(stored[HeaderSize:SegmentSize+10]), iotest.ErrReader(cause))
		}
		sequential, err := object.NewReader(source())
		if err != nil {
			t.Fatal(err)
		}
		for name, r := range map[string]io.Reader{"sequential": sequential, "range": object.NewRangeReader(source(), span)} {
			if _, err := io.ReadAll(r); !errors.Is(err, cause) || errors.Is(err, ErrCorrupt) {
				t.Errorf("%s, %v: %v", name, cause, err)
			}
		}
	}
}

// After a failure a reader never says io.EOF, which would read as a good end.
func TestAReaderRepeatsItsError(t *testing.T) {
	key := testKey(t, projectA, 1, 7)
	stored := seal(t, key, ClassArtifacts, plaintext(100))
	stored[len(stored)-1] ^= 1
	object, err := open(stored, key)
	if err != nil {
		t.Fatal(err)
	}
	span, _ := SpanOf(int64(len(stored)), 0, 100)
	sequential, err := object.NewReader(bytes.NewReader(stored[HeaderSize:]))
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]io.Reader{
		"sequential": sequential, "range": object.NewRangeReader(bytes.NewReader(stored[HeaderSize:]), span),
	} {
		for range 3 {
			if n, err := r.Read(make([]byte, 10)); n != 0 || !errors.Is(err, ErrCorrupt) {
				t.Errorf("%s: %d, %v", name, n, err)
			}
		}
	}
}

func TestKeys(t *testing.T) {
	for name, make := range map[string]func() (*ProjectKey, error){
		"no project":        func() (*ProjectKey, error) { return NewProjectKey(KeyRef{Version: 1}, keyBytes(1)) },
		"no version":        func() (*ProjectKey, error) { return NewProjectKey(KeyRef{Project: projectA}, keyBytes(1)) },
		"a short key":       func() (*ProjectKey, error) { return NewProjectKey(KeyRef{projectA, 1}, keyBytes(1)[:16]) },
		"a version too big": func() (*ProjectKey, error) { return NewProjectKey(KeyRef{projectA, MaxKeyVersion + 1}, keyBytes(1)) },
	} {
		if key, err := make(); !errors.Is(err, ErrInvalidKey) || key != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	key := testKey(t, projectA, 1, 7)
	stored := seal(t, key, ClassArtifacts, []byte("text"))
	clone, err := key.Clone()
	if err != nil {
		t.Fatal(err)
	}
	key.Destroy()
	if key.key != [KeySize]byte{} {
		t.Error("Destroy left the key in memory")
	}
	if _, err := key.Clone(); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("clone of a destroyed key: %v", err)
	}
	if _, err := NewWriter(io.Discard, key, ClassArtifacts); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("write with a destroyed key: %v", err)
	}
	if _, err := readAll(stored, key); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("read with a destroyed key: %v", err)
	}
	if got, err := readAll(stored, clone); err != nil || string(got) != "text" {
		t.Errorf("the clone does not work after the original was destroyed: %v", err)
	}
	if _, err := NewWriter(io.Discard, clone, 0); !errors.Is(err, ErrInvalidClass) {
		t.Errorf("no class: %v", err)
	}
	if _, err := NewWriter(io.Discard, clone, 1234); !errors.Is(err, ErrInvalidClass) {
		t.Errorf("an unknown class: %v", err)
	}
}

func TestNothingPrintsAKey(t *testing.T) {
	key := testKey(t, projectA, 1, 0xab)
	object, err := open(seal(t, key, ClassArtifacts, []byte("text")), key)
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%d", "%q"} {
		for _, value := range []any{key, object, []any{key, object}} {
			text := strings.ToLower(fmt.Sprintf(verb, value))
			for _, secret := range []string{"abab", "171 171", "0xab", hex.EncodeToString(object.dataKey), strings.Trim(fmt.Sprintf("%d", object.dataKey), "[]")} {
				if strings.Contains(text, secret) {
					t.Errorf("%s of %T prints a key", verb, value)
				}
			}
		}
	}
}

func TestClassNamesAreStable(t *testing.T) {
	seen := map[string]bool{}
	for class, name := range classNames {
		if class == 0 || seen[name] || class.String() != name || !class.Valid() {
			t.Errorf("class %d has the name %q", class, name)
		}
		seen[name] = true
	}
	if DataClass(0).Valid() || DataClass(77).Valid() || DataClass(77).String() != "class_77" {
		t.Error("an unknown class is valid")
	}
}
