package projectbackup

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
)

// Writer writes an archive as one zip, entry by entry, to a stream. Nothing is
// held whole: an entry is copied through a hash and a counter. The manifest is
// written last, because it holds the hash and the size of every other entry.
type Writer struct {
	zw      *zip.Writer
	records []EntryRecord
	names   map[string]bool
	total   int64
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
	entry, err := w.zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
	if err != nil {
		return fmt.Errorf("projectbackup: start entry: %w", err)
	}
	hash := sha256.New()
	counted, err := io.Copy(io.MultiWriter(entry, hash), io.LimitReader(r, limit+1))
	if err != nil {
		return fmt.Errorf("projectbackup: write entry: %w", err)
	}
	if counted > limit {
		return ErrLimits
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
