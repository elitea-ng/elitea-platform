package objcrypt

import (
	"crypto/rand"
	"fmt"
	"io"

	"github.com/tink-crypto/tink-go/v2/streamingaead/subtle"
)

const hkdfHash = "SHA256"

func newStream(dataKey []byte) (*subtle.AESGCMHKDF, error) {
	stream, err := subtle.NewAESGCMHKDF(dataKey, hkdfHash, KeySize, SegmentSize, EnvelopeSize)
	if err != nil {
		return nil, fmt.Errorf("objcrypt: prepare the stream: %w", ErrInvalidKey)
	}
	return stream, nil
}

// Writer encrypts one object. The length need not be known.
type Writer struct {
	stream io.WriteCloser
	failed error
	closed bool
}

// NewWriter makes a new data key, wraps it with key, and writes the header of
// the object to dst. Write then takes the plaintext, and Close writes the end
// of the object.
//
// Close says that the plaintext is complete. When the source of the plaintext
// fails, do NOT call Close: without it the object has no end and no reader
// accepts it. Give up the upload instead.
func NewWriter(dst io.Writer, key *ProjectKey, class DataClass) (*Writer, error) {
	if !class.Valid() {
		return nil, ErrInvalidClass
	}
	dataKey := make([]byte, KeySize)
	defer clear(dataKey)
	if _, err := rand.Read(dataKey); err != nil {
		return nil, fmt.Errorf("objcrypt: make a data key: %w", err)
	}
	envelope := newEnvelope(key.Ref(), class)
	wrapped, err := key.wrap(dataKey, wrapAAD(envelope))
	if err != nil {
		return nil, err
	}
	copy(envelope[offWrapped:], wrapped)
	stream, err := newStream(dataKey)
	if err != nil {
		return nil, err
	}
	if _, err := dst.Write(envelope); err != nil {
		return nil, fmt.Errorf("objcrypt: write the envelope: %w", err)
	}
	w, err := stream.NewEncryptingWriter(dst, envelope)
	if err != nil {
		return nil, fmt.Errorf("objcrypt: write the stream header: %w", err)
	}
	return &Writer{stream: w}, nil
}

// Write encrypts p. After an error every later call gives the same error.
func (w *Writer) Write(p []byte) (int, error) {
	if w.failed != nil {
		return 0, w.failed
	}
	if w.closed {
		return 0, ErrClosed
	}
	n, err := w.stream.Write(p)
	if err != nil {
		w.failed = fmt.Errorf("objcrypt: write a segment: %w", err)
	}
	return n, w.failed
}

// Close writes the last segment. It does not close dst. After a failed Write it
// writes nothing and gives that error, so a broken object never gets an end.
func (w *Writer) Close() error {
	if w.failed != nil || w.closed {
		return w.failed
	}
	w.closed = true
	if err := w.stream.Close(); err != nil {
		w.failed = fmt.Errorf("objcrypt: write the last segment: %w", err)
	}
	return w.failed
}
