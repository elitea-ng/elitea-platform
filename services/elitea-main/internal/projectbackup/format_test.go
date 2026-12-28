package projectbackup

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const testPassphrase = "correct horse battery staple"

func testManifest() Manifest {
	return Manifest{Categories: []CategoryRecord{{Category: CategoryDefinitions, Included: true}}}
}

func buildArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := NewWriter(&out)
	if _, ok := files[DefinitionsName]; !ok {
		files[DefinitionsName] = []byte(`{"applications":[],"toolkits":[],"skills":[]}`)
	}
	for name, data := range files {
		if err := w.AddBytes(name, data); err != nil {
			t.Fatalf("add %s: %v", name, err)
		}
	}
	if err := w.Close(testManifest()); err != nil {
		t.Fatalf("close: %v", err)
	}
	return out.Bytes()
}

func TestWriterReaderRoundTrip(t *testing.T) {
	data := buildArchive(t, map[string][]byte{DefinitionsName: []byte(`{"a":1}`)})
	r, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.ReadAll(DefinitionsName, 1<<20)
	if err != nil || string(got) != `{"a":1}` {
		t.Fatalf("read: %q %v", got, err)
	}
}

func TestReaderRefusesBadNames(t *testing.T) {
	for _, name := range []string{"../evil", "/abs", "a\\b", "files/../x", "other.txt", "files/zz"} {
		var out bytes.Buffer
		zw := zip.NewWriter(&out)
		f, _ := zw.Create(name)
		_, _ = f.Write([]byte("x"))
		_ = zw.Close()
		if _, err := Open(bytes.NewReader(out.Bytes()), int64(out.Len())); !errors.Is(err, ErrUnreadable) {
			t.Errorf("name %q: got %v", name, err)
		}
	}
}

func TestReaderRefusesDuplicateNames(t *testing.T) {
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for range 2 {
		f, _ := zw.Create(DefinitionsName)
		_, _ = f.Write([]byte("{}"))
	}
	_ = zw.Close()
	if _, err := Open(bytes.NewReader(out.Bytes()), int64(out.Len())); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
}

func TestReaderRefusesUnknownMajor(t *testing.T) {
	m := testManifest()
	m.Schema, m.FormatMajor = Schema, FormatMajor+1
	if err := m.Validate(); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("got %v", err)
	}
}

func TestReaderChecksHash(t *testing.T) {
	sum := sha256.Sum256([]byte("hello"))
	name := FilesPrefix + hex.EncodeToString(sum[:])
	data := buildArchive(t, map[string][]byte{name: []byte("hello")})
	r, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadAll(name, 100); err != nil {
		t.Fatal(err)
	}
	// Change the manifest hash of the entry: reading must fail.
	r.manifest.index = nil // the test edits the list; the lookup falls back to it
	for i := range r.manifest.Entries {
		if r.manifest.Entries[i].Name == name {
			r.manifest.Entries[i].SHA256 = strings.Repeat("0", 64)
		}
	}
	if _, err := r.ReadAll(name, 100); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
}

func TestSealedRoundTripAndTamper(t *testing.T) {
	plain := bytes.Repeat([]byte("secret-free data "), 20000)
	key, err := NewKey(testPassphrase, KDFParams{Time: 1, MemoryKiB: 1024, Threads: 1})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	sw, _ := NewSealedWriter(&out, key)
	if _, err := sw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	enc := out.Bytes()
	if bytes.Contains(enc, []byte("secret-free")) {
		t.Fatal("plaintext in ciphertext")
	}
	derived, err := KeyFromPassphrase(bytes.NewReader(enc), testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := OpenSealed(bytes.NewReader(enc), int64(len(enc)), derived)
	if err != nil || sr.Verify() != nil {
		t.Fatalf("open: %v", err)
	}
	buf := make([]byte, len(plain))
	if n, _ := sr.ReadAt(buf, 0); n != len(plain) || !bytes.Equal(buf, plain) {
		t.Fatal("round trip differs")
	}
	// wrong passphrase
	wrong, _ := KeyFromPassphrase(bytes.NewReader(enc), "another passphrase here")
	if sr2, err := OpenSealed(bytes.NewReader(enc), int64(len(enc)), wrong); err == nil {
		if sr2.Verify() == nil {
			t.Fatal("wrong passphrase opened")
		}
	}
	// truncation (drops the final segment)
	cut := enc[:len(enc)-(segmentSize+sealTagSize)]
	if sr3, err := OpenSealed(bytes.NewReader(cut), int64(len(cut)), derived); err == nil && sr3.Verify() == nil {
		t.Fatal("truncated archive verified")
	}
	// flipped byte
	flipped := append([]byte(nil), enc...)
	flipped[len(flipped)/2] ^= 1
	if sr4, err := OpenSealed(bytes.NewReader(flipped), int64(len(flipped)), derived); err == nil && sr4.Verify() == nil {
		t.Fatal("changed archive verified")
	}
}

func TestPassphraseStrength(t *testing.T) {
	if err := CheckPassphrase("short"); !errors.Is(err, ErrPassphraseWeak) {
		t.Fatalf("got %v", err)
	}
	if err := CheckPassphrase(testPassphrase); err != nil {
		t.Fatal(err)
	}
}

func TestKeyNeverPrints(t *testing.T) {
	key, _ := NewKey(testPassphrase, KDFParams{Time: 1, MemoryKiB: 1024, Threads: 1})
	for _, text := range []string{key.String(), key.GoString()} {
		if strings.Contains(text, hex.EncodeToString(key.bytes[:4])) {
			t.Fatal("key printed")
		}
	}
}

func rawZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for name, data := range entries {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func manifestJSON(t *testing.T, entries []EntryRecord) []byte {
	t.Helper()
	m := testManifest()
	m.Schema, m.FormatMajor, m.FormatMinor = Schema, FormatMajor, FormatMinor
	m.Entries = entries
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func recordOf(name string, data []byte) EntryRecord {
	sum := sha256.Sum256(data)
	return EntryRecord{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

// Removing the hash check of ReadAll lets an edited entry through: this test
// fails then.
func TestAnEditedEntryFailsItsHash(t *testing.T) {
	good := []byte(`{"applications":[]}`)
	edited := []byte(`{"applications":[{"name":"planted"}]}`)
	// The manifest names the good entry; the zip holds the edited one, same size is not needed.
	data := rawZip(t, map[string][]byte{
		DefinitionsName: edited,
		ManifestName:    manifestJSON(t, []EntryRecord{recordOf(DefinitionsName, good)}),
	})
	if _, err := Open(bytes.NewReader(data), int64(len(data))); !errors.Is(err, ErrUnreadable) {
		// Different size is refused at open; the same size is refused at read.
		t.Fatalf("open: %v", err)
	}
	sameSize := []byte(`{"applications":[1,1]}`)
	record := recordOf(DefinitionsName, good)
	record.Size = int64(len(sameSize))
	data = rawZip(t, map[string][]byte{DefinitionsName: sameSize, ManifestName: manifestJSON(t, []EntryRecord{record})})
	r, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadAll(DefinitionsName, 1<<20); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("an edited entry was read: %v", err)
	}
}

// Removing the "nothing the manifest does not name" rule lets a planted entry in.
func TestAnEntryTheManifestDoesNotNameIsRefused(t *testing.T) {
	defs := []byte(`{}`)
	data := rawZip(t, map[string][]byte{
		DefinitionsName: defs, MemoryName: []byte("{}\n"),
		ManifestName: manifestJSON(t, []EntryRecord{recordOf(DefinitionsName, defs)}),
	})
	if _, err := Open(bytes.NewReader(data), int64(len(data))); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
}

// Removing the ratio limit lets a bomb through.
func TestACompressionBombIsRefusedByTheRatio(t *testing.T) {
	zeros := make([]byte, 8<<20)
	data := rawZipDeflated(t, map[string][]byte{DefinitionsName: zeros, ManifestName: manifestJSON(t, []EntryRecord{recordOf(DefinitionsName, zeros)})})
	if _, err := Open(bytes.NewReader(data), int64(len(data))); !errors.Is(err, ErrLimits) {
		t.Fatalf("got %v", err)
	}
}

func rawZipDeflated(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for name, data := range entries {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(data)
	}
	_ = zw.Close()
	return out.Bytes()
}

func TestAnUnknownMajorOfTheFormatIsRefusedAtOpen(t *testing.T) {
	defs := []byte(`{}`)
	m := testManifest()
	m.Schema, m.FormatMajor = Schema, FormatMajor+1
	m.Entries = []EntryRecord{recordOf(DefinitionsName, defs)}
	manifest, _ := json.Marshal(m)
	data := rawZip(t, map[string][]byte{DefinitionsName: defs, ManifestName: manifest})
	if _, err := Open(bytes.NewReader(data), int64(len(data))); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("got %v", err)
	}
}

func TestAnEncryptedArchiveIsNotReadAsAZip(t *testing.T) {
	if _, err := Open(bytes.NewReader([]byte("ELBKENC1plus more bytes that are not a zip")), 42); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
}

// Without the stored method for an entry above the 200:1 rule, the writer packs
// a repetitive file past the rule that the reader enforces and the backup the
// server made cannot be opened: this test fails then.
func TestAHugeRepetitiveFileIsStoredAndRoundTrips(t *testing.T) {
	huge := bytes.Repeat([]byte("abcdefgh"), 4<<20/8*3) // 12 MiB of one repeated word
	name := FilesPrefix + hex.EncodeToString(func() []byte { s := sha256.Sum256(huge); return s[:] }())
	var out bytes.Buffer
	w := NewWriter(&out).WithTempDir(t.TempDir())
	if err := w.AddBytes(DefinitionsName, []byte(`{"applications":[],"toolkits":[],"skills":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.AddBytes(name, huge); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := w.Close(testManifest()); err != nil {
		t.Fatal(err)
	}
	r, err := Open(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatalf("the reader refuses what the writer wrote: %v", err)
	}
	back, err := r.ReadAll(name, int64(len(huge))+1)
	if err != nil || !bytes.Equal(back, huge) {
		t.Fatalf("round trip: %v", err)
	}
	// A file that packs within the rule is still packed.
	mixed := make([]byte, 2<<20)
	seed := uint32(7)
	for i := range mixed {
		seed = seed*1664525 + 1013904223
		mixed[i] = 'a' + byte(seed>>24)%16 // four bits of choice per byte: packs about two to one
	}
	var second bytes.Buffer
	w2 := NewWriter(&second).WithTempDir(t.TempDir())
	if err := w2.AddBytes(DefinitionsName, []byte(`{"applications":[],"toolkits":[],"skills":[]}`)); err != nil {
		t.Fatal(err)
	}
	mixedName := FilesPrefix + hex.EncodeToString(func() []byte { s := sha256.Sum256(mixed); return s[:] }())
	if err := w2.AddBytes(mixedName, mixed); err != nil {
		t.Fatal(err)
	}
	if err := w2.Close(testManifest()); err != nil {
		t.Fatal(err)
	}
	if second.Len() > len(mixed)*8/10 {
		t.Errorf("a normal text was stored without packing: %d of %d", second.Len(), len(mixed))
	}
}
