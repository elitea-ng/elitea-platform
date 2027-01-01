package objcrypt

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/tink-crypto/tink-go/v2/subtle"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Object opens the segments of one object. It holds the data key of the object:
// use it for one request and do not keep it. It is safe for concurrent use.
type Object struct {
	header   Header
	dataKey  []byte
	segments cipher.AEAD
}

// Open checks that the object is of the project and the class that the caller is
// authorised for, and unwraps its data key. project and class come from the
// request or the job, never from the name of the object or from its header.
// header.KeyRef names the version of the key that is needed.
func Open(header Header, key *ProjectKey, project objectids.ProjectID, class DataClass) (*Object, error) {
	ref := header.KeyRef()
	switch {
	case ref.Project != project || key.Ref().Project != project:
		return nil, ErrProjectMismatch
	case header.Class() != class:
		return nil, ErrClassMismatch
	case key.Ref().Version != ref.Version:
		return nil, ErrKeyVersionMismatch
	}
	dataKey, err := key.unwrap(header.wrappedKey(), wrapAAD(header.envelope()))
	if err != nil {
		return nil, err
	}
	// The key of the segments, as Tink derives it: HKDF over the data key with
	// the salt of the stream, and the associated data (our envelope) as info.
	stream := header.streamHeader()
	segmentKey, err := subtle.ComputeHKDF(hkdfHash, dataKey, stream[1:1+saltSize], header.envelope(), KeySize)
	if err != nil {
		return nil, fmt.Errorf("objcrypt: derive the segment key: %w", ErrInvalidKey)
	}
	defer clear(segmentKey)
	block, err := aes.NewCipher(segmentKey)
	if err != nil {
		return nil, ErrInvalidKey
	}
	segments, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrInvalidKey
	}
	return &Object{header: header, dataKey: dataKey, segments: segments}, nil
}

// Destroy clears the data key of the object and drops the cipher of its segments.
// Call it when the reader that the object made is closed: the key is then in memory
// for the length of one request. A read after Destroy fails with ErrInvalidKey.
// Destroy is not safe to call while another goroutine reads.
func (o *Object) Destroy() {
	clear(o.dataKey)
	o.dataKey = nil
	o.segments = nil
}

// Format implements fmt.Formatter, so that no verb prints the data key.
func (o *Object) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "objcrypt.Object[redacted]")
}

// NewReader reads the whole object from start to end. stored starts right after
// the header, at stored byte HeaderSize. The end of the object is proved when
// Read returns io.EOF: until then the caller has a part of it.
func (o *Object) NewReader(stored io.Reader) (io.Reader, error) {
	if o.dataKey == nil {
		return nil, ErrInvalidKey
	}
	stream, err := newStream(o.dataKey)
	if err != nil {
		return nil, err
	}
	source := &sourceReader{r: stored}
	plain, err := stream.NewDecryptingReader(io.MultiReader(bytes.NewReader(o.header.streamHeader()), source), o.header.envelope())
	if err != nil {
		return nil, source.explain()
	}
	return &stickyReader{read: func(p []byte) (int, error) {
		n, err := plain.Read(p)
		if err != nil && err != io.EOF {
			return 0, source.explain()
		}
		return n, err
	}}, nil
}

// NewRangeReader reads the range of span. stored starts at stored byte
// span.Offset; bytes after span.Length are not read.
func (o *Object) NewRangeReader(stored io.Reader, span Span) io.Reader {
	r := &rangeReader{object: o, source: &sourceReader{r: stored}, span: span, segment: span.first}
	return &stickyReader{read: r.read}
}

type rangeReader struct {
	object  *Object
	source  *sourceReader
	span    Span
	segment int64  // the next segment to open
	buffer  []byte // one stored segment
	plain   []byte // opened bytes that the caller has not read
	sent    int64  // plaintext bytes that the caller has
}

func (r *rangeReader) read(p []byte) (int, error) {
	if r.span.segments == 0 {
		return 0, ErrRange // a zero Span
	}
	// An empty range opens its one segment too, before it says io.EOF.
	for len(r.plain) == 0 {
		if r.segment > r.span.first && r.sent == r.span.want {
			return 0, io.EOF
		}
		if err := r.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.plain)
	r.plain = r.plain[n:]
	r.sent += int64(n)
	return n, nil
}

// next reads and opens one whole segment, and keeps the part that is in the range.
func (r *rangeReader) next() error {
	start := storedStart(r.segment)
	size := min(r.span.stored, (r.segment+1)*SegmentSize) - start
	if r.buffer == nil {
		r.buffer = make([]byte, min(r.span.Length, SegmentSize))
	}
	segment := r.buffer[:size]
	if _, err := io.ReadFull(r.source, segment); err != nil {
		return r.source.explain()
	}
	plain, err := r.object.openSegment(segment, r.segment, r.segment == r.span.segments-1)
	if err != nil {
		return err
	}
	if r.segment == r.span.first {
		plain = plain[r.span.skip:]
	}
	r.plain = plain[:min(int64(len(plain)), r.span.want-r.sent)]
	r.segment++
	return nil
}

// openSegment opens segment number index in place. The nonce is the prefix of
// the stream, the number of the segment and the flag of the last segment, so a
// segment in another place, or the wrong end, does not open.
func (o *Object) openSegment(segment []byte, index int64, last bool) ([]byte, error) {
	if o.segments == nil {
		return nil, ErrInvalidKey
	}
	var nonce [nonceSize]byte
	copy(nonce[:], o.header.streamHeader()[1+saltSize:])
	binary.BigEndian.PutUint32(nonce[noncePrefixSize:], uint32(index))
	if last {
		nonce[nonceSize-1] = 1
	}
	plain, err := o.segments.Open(segment[:0], nonce[:], segment, nil)
	if err != nil {
		return nil, ErrCorrupt
	}
	return plain, nil
}

// sourceReader remembers why the storage stopped, so that a lost connection is
// not reported as a changed object. A plain io.EOF is the end of the stored
// bytes: when it comes too early the object is short.
type sourceReader struct {
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

func (s *sourceReader) explain() error {
	if s.err != nil {
		return fmt.Errorf("objcrypt: read the stored object: %w", s.err)
	}
	return ErrCorrupt
}

// stickyReader repeats the first error. Tink's reader answers io.EOF when it is
// read again after the last segment failed, which would look like a good end.
type stickyReader struct {
	read func([]byte) (int, error)
	err  error
}

func (s *stickyReader) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	n, err := s.read(p)
	s.err = err
	return n, err
}
