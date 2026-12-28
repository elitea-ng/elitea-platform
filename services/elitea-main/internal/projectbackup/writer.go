package projectbackup

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Writer writes an archive as one zip, entry by entry, to a stream. Nothing is
// held whole: an entry is copied through a hash and a counter. The manifest is
// written last, because it holds the hash and the size of every other entry.
type Writer struct {
	zw      *zip.Writer
	records []EntryRecord
	names   map[string]bool
	total   int64
	tempDir string
}

// ratioFloor is the size under which the ratio rule does not apply.
const ratioFloor = 1 << 20

// WithTempDir sets where a large entry is spilled while it is measured.
func (w *Writer) WithTempDir(dir string) *Writer {
	w.tempDir = dir
	return w
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

// packedSize is what the file would take packed the way the zip writer packs.
func packedSize(f *os.File) (int64, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	counter := &countWriter{}
	packer, err := flate.NewWriter(counter, flate.DefaultCompression)
	if err != nil {
		return 0, err
	}
	if _, err := io.Copy(packer, f); err != nil {
		return 0, err
	}
	if err := packer.Close(); err != nil {
		return 0, err
	}
	return counter.n, nil
}

// NewWriter starts an archive on w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{zw: zip.NewWriter(w), names: map[string]bool{}}
}

// Add copies r into a new entry. The name must be valid and new. An entry over
// its limit fails the write.
func (w *Writer) Add(name string, r io.Reader) error {
	if !ValidEntryName(name) || name == ManifestName {
		return fmt.Errorf("projectbackup: entry name %q is not allowed", name)
	}
	if w.names[name] {
		return fmt.Errorf("projectbackup: entry %q written twice", name)
	}
	if len(w.names) >= MaxEntries {
		return ErrLimits
	}
	limit := entryLimit(name)
	hash := sha256.New()
	// An entry up to the floor of the ratio rule is held in memory and packed.
	// A larger one goes to a temp file first, is packed once to count what it
	// would take, and is STORED when it would pack past the rule that the
	// reader enforces: the writer and the reader must agree, or a backup that
	// the server made could not be opened.
	head, err := io.ReadAll(io.LimitReader(r, ratioFloor+1))
	if err != nil {
		return fmt.Errorf("projectbackup: read entry: %w", err)
	}
	method := zip.Deflate
	var body io.Reader
	var counted int64
	if len(head) <= ratioFloor {
		hash.Write(head)
		counted = int64(len(head))
		body = bytes.NewReader(head)
	} else {
		temp, err := os.CreateTemp(w.tempDir, "project-entry-*")
		if err != nil {
			return fmt.Errorf("projectbackup: spill entry: %w", err)
		}
		defer func() { _ = temp.Close(); _ = os.Remove(temp.Name()) }()
		counted, err = io.Copy(io.MultiWriter(temp, hash), io.MultiReader(bytes.NewReader(head), io.LimitReader(r, limit+1-int64(len(head)))))
		if err != nil {
			return fmt.Errorf("projectbackup: spill entry: %w", err)
		}
		if counted > limit {
			return ErrLimits
		}
		packed, err := packedSize(temp)
		if err != nil {
			return fmt.Errorf("projectbackup: measure entry: %w", err)
		}
		if uint64(counted) > uint64(MaxRatio)*(uint64(packed)+1) {
			method = zip.Store
		}
		if _, err := temp.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("projectbackup: spill entry: %w", err)
		}
		body = temp
	}
	if counted > limit {
		return ErrLimits
	}
	entry, err := w.zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
	if err != nil {
		return fmt.Errorf("projectbackup: start entry: %w", err)
	}
	if _, err := io.Copy(entry, body); err != nil {
		return fmt.Errorf("projectbackup: write entry: %w", err)
	}
	w.total += counted
	if w.total > MaxTotalUncompressed {
		return ErrLimits
	}
	w.names[name] = true
	w.records = append(w.records, EntryRecord{Name: name, Size: counted, SHA256: hex.EncodeToString(hash.Sum(nil))})
	return nil
}

// AddBytes writes a small entry from memory.
func (w *Writer) AddBytes(name string, data []byte) error {
	return w.Add(name, bytes.NewReader(data))
}

// AddJSON writes a value as one JSON entry.
func (w *Writer) AddJSON(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("projectbackup: encode %s: %w", name, err)
	}
	return w.AddBytes(name, data)
}

// Records are the entries written so far.
func (w *Writer) Records() []EntryRecord { return append([]EntryRecord(nil), w.records...) }

// Close writes the manifest, with the entries of this writer, and ends the
// zip. It does not close the stream under it.
func (w *Writer) Close(manifest Manifest) error {
	manifest.Entries = w.Records()
	if manifest.Schema == "" {
		manifest.Schema = Schema
	}
	manifest.FormatMajor, manifest.FormatMinor = FormatMajor, FormatMinor
	if err := manifest.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("projectbackup: encode the manifest: %w", err)
	}
	entry, err := w.zw.CreateHeader(&zip.FileHeader{Name: ManifestName, Method: zip.Deflate})
	if err != nil {
		return fmt.Errorf("projectbackup: start the manifest: %w", err)
	}
	if _, err := entry.Write(data); err != nil {
		return fmt.Errorf("projectbackup: write the manifest: %w", err)
	}
	return w.zw.Close()
}
