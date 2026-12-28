package objcrypt

import "math"

// The sizes of the format, in bytes.
const (
	// EnvelopeSize is the fixed envelope at the start of an object.
	EnvelopeSize = 128
	// HeaderSize is the envelope and the header of the Tink stream. A reader
	// needs these bytes before it can open a segment.
	HeaderSize = EnvelopeSize + streamHeaderSize
	// SegmentSize is the stored size of a segment. Segment k is the stored
	// bytes from k*SegmentSize; the header takes the start of segment 0.
	SegmentSize = 64 << 10

	streamHeaderSize = 1 + saltSize + noncePrefixSize
	saltSize         = 32
	noncePrefixSize  = 7
	nonceSize        = 12
	tagSize          = 16

	segmentPlaintext      = SegmentSize - tagSize
	firstSegmentPlaintext = segmentPlaintext - HeaderSize

	// maxSegments is the limit of the segment counter of Tink.
	maxSegments = math.MaxUint32
	// MaxPlaintextLength is the longest object that the format can hold.
	MaxPlaintextLength = maxSegments*segmentPlaintext - HeaderSize
)

// StoredLength is the stored length of an object with this many bytes of
// plaintext.
func StoredLength(plaintext int64) (int64, error) {
	if plaintext < 0 {
		return 0, ErrRange
	}
	if plaintext > MaxPlaintextLength {
		return 0, ErrTooLarge
	}
	// The header counts as part of segment 0, so an empty object has one segment.
	segments := ceilDiv(plaintext+HeaderSize, segmentPlaintext)
	return plaintext + HeaderSize + segments*tagSize, nil
}

// PlaintextLength is the length of the plaintext of an object with this stored
// length. It is computed and not authenticated: an object that was shortened
// gives a smaller length here, and fails when its end is read. A stored length
// that no writer makes is ErrCorrupt.
func PlaintextLength(stored int64) (int64, error) {
	if stored < HeaderSize+tagSize {
		return 0, ErrCorrupt
	}
	segments := segmentCount(stored)
	if segments > maxSegments {
		return 0, ErrTooLarge
	}
	// Only an empty object has an empty segment.
	if segments > 1 && stored-(segments-1)*SegmentSize <= tagSize {
		return 0, ErrCorrupt
	}
	return stored - HeaderSize - segments*tagSize, nil
}

func segmentCount(stored int64) int64 { return ceilDiv(stored, SegmentSize) }

func ceilDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 {
		q++
	}
	return q
}

// Span is the stored bytes that hold a range of the plaintext: whole segments.
type Span struct {
	// Offset and Length are the stored bytes to fetch.
	Offset int64
	Length int64

	first    int64 // the first segment
	segments int64 // the number of segments of the whole object
	stored   int64 // the stored length of the whole object
	skip     int64 // plaintext bytes to drop from the first segment
	want     int64 // plaintext bytes to return
}

// SpanOf maps the plaintext range [offset, offset+length) of an object with this
// stored length to the stored bytes that hold it. The range must be inside the
// object. An empty range still names one segment, so that the reader
// authenticates something before it answers.
func SpanOf(stored, offset, length int64) (Span, error) {
	total, err := PlaintextLength(stored)
	if err != nil {
		return Span{}, err
	}
	if offset < 0 || length < 0 || offset > total || length > total-offset {
		return Span{}, ErrRange
	}
	lastByte := max(0, total-1)
	first, skip := locate(min(offset, lastByte))
	if offset > lastByte {
		// An empty range at the end of the object.
		skip = offset - segmentStart(first)
	}
	last := first
	if length > 0 {
		last, _ = locate(offset + length - 1)
	}
	span := Span{first: first, segments: segmentCount(stored), stored: stored, skip: skip, want: length}
	span.Offset = storedStart(first)
	span.Length = min(stored, (last+1)*SegmentSize) - span.Offset
	return span, nil
}

// locate gives the segment of a plaintext byte and its place in the segment.
func locate(offset int64) (segment, within int64) {
	shifted := offset + HeaderSize
	segment, within = shifted/segmentPlaintext, shifted%segmentPlaintext
	if segment == 0 {
		within -= HeaderSize
	}
	return segment, within
}

// segmentStart is the plaintext offset of the first byte of a segment.
func segmentStart(segment int64) int64 {
	if segment == 0 {
		return 0
	}
	return segment*segmentPlaintext - HeaderSize
}

// storedStart is the stored offset of the ciphertext of a segment.
func storedStart(segment int64) int64 {
	if segment == 0 {
		return HeaderSize
	}
	return segment * SegmentSize
}
