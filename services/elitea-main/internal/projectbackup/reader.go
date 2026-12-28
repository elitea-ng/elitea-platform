package projectbackup

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"sort"
)

// Reader reads an archive that came from outside. The file is hostile input.
// Open checks every name, size and ratio and the list of the manifest before it
// returns; an entry is checked again, by size and SHA-256, while it is read.
type Reader struct {
	zr       *zip.Reader
	files    map[string]*zip.File
	manifest Manifest
}

// Open reads the directory of the zip and the manifest. size is the size of
// the file. It refuses, with ErrUnreadable, ErrUnsupportedVersion or
// ErrLimits, anything that is not a valid archive; the refusal names no text of
// the archive.
func Open(ra io.ReaderAt, size int64) (*Reader, error) {
	if size <= 0 || size > MaxArchiveBytes {
		return nil, ErrLimits
	}
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return nil, ErrUnreadable
	}
	if len(zr.File) > MaxEntries+1 {
		return nil, ErrLimits
	}
	files := make(map[string]*zip.File, len(zr.File))
	var total uint64
	for _, file := range zr.File {
		name := file.Name
		if !ValidEntryName(name) {
			return nil, ErrUnreadable
		}
		if _, twice := files[name]; twice {
			return nil, ErrUnreadable
		}
		if file.Flags&0x1 != 0 || (file.Method != zip.Store && file.Method != zip.Deflate) {
			return nil, ErrUnreadable
		}
		if file.UncompressedSize64 > uint64(entryLimit(name)) {
			return nil, ErrLimits
		}
		// A small entry may pack well. A large one may not pack past the ratio.
		if file.UncompressedSize64 > 1<<20 && file.UncompressedSize64 > uint64(MaxRatio)*(file.CompressedSize64+1) {
			return nil, ErrLimits
		}
		total += file.UncompressedSize64
		if total > MaxTotalUncompressed {
			return nil, ErrLimits
		}
		files[name] = file
	}
	manifestFile, ok := files[ManifestName]
	if !ok {
		return nil, ErrUnreadable
	}
	reader := &Reader{zr: zr, files: files}
	data, err := reader.readUnchecked(manifestFile, entryLimit(ManifestName))
	if err != nil {
		return nil, err
	}
	manifest, err := DecodeManifest(data)
	if err != nil {
		return nil, err
	}
	// The zip holds the manifest and the entries it names, and nothing else.
	if len(files) != len(manifest.Entries)+1 {
		return nil, ErrUnreadable
	}
	for _, entry := range manifest.Entries {
		file, present := files[entry.Name]
		if !present || file.UncompressedSize64 != uint64(entry.Size) {
			return nil, ErrUnreadable
		}
	}
	reader.manifest = manifest
	return reader, nil
}

// Manifest is the manifest of the archive.
func (r *Reader) Manifest() Manifest { return r.manifest }

// Names are the entries of the archive without the manifest, sorted.
func (r *Reader) Names() []string {
	names := make([]string, 0, len(r.manifest.Entries))
	for _, entry := range r.manifest.Entries {
		names = append(names, entry.Name)
	}
	sort.Strings(names)
	return names
}

// Open streams one entry. The reader fails with ErrUnreadable at the end if the
// size or the SHA-256 differs from the manifest, so a consumer that reads to the
// end is told; a consumer must not act on an entry before the end.
func (r *Reader) Open(name string) (io.ReadCloser, error) {
	record, ok := r.manifest.Entry(name)
	if !ok {
		return nil, ErrUnreadable
	}
	file, ok := r.files[name]
	if !ok {
		return nil, ErrUnreadable
	}
	rc, err := file.Open()
	if err != nil {
		return nil, ErrUnreadable
	}
	return &verifyingReader{rc: rc, want: record, hash: sha256.New()}, nil
}

// ReadAll reads one entry whole, up to max bytes, and checks it.
func (r *Reader) ReadAll(name string, max int64) ([]byte, error) {
	record, ok := r.manifest.Entry(name)
	if !ok {
		return nil, ErrUnreadable
	}
	if record.Size > max {
		return nil, ErrLimits
	}
	rc, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// readUnchecked reads the manifest, which no other entry vouches for. It is
// bounded by its limit and by its declared size.
func (r *Reader) readUnchecked(file *zip.File, limit int64) ([]byte, error) {
	rc, err := file.Open()
	if err != nil {
		return nil, ErrUnreadable
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil || int64(len(data)) > limit || uint64(len(data)) != file.UncompressedSize64 {
		return nil, ErrUnreadable
	}
	return data, nil
}

type verifyingReader struct {
	rc   io.ReadCloser
	want EntryRecord
	hash hash.Hash
	read int64
	done bool
	err  error
}

func (v *verifyingReader) Read(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	n, err := v.rc.Read(p)
	if n > 0 {
		v.read += int64(n)
		if v.read > v.want.Size {
			v.err = ErrUnreadable
			return 0, v.err
		}
		v.hash.Write(p[:n])
	}
	if err == io.EOF {
		if v.read != v.want.Size || hex.EncodeToString(v.hash.Sum(nil)) != v.want.SHA256 {
			v.err = ErrUnreadable
			return n, v.err
		}
		v.done = true
		return n, io.EOF
	}
	if err != nil {
		v.err = ErrUnreadable
		return n, v.err
	}
	return n, nil
}

func (v *verifyingReader) Close() error { return v.rc.Close() }
