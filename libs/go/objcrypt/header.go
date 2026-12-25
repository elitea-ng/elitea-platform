package objcrypt

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	formatVersion = 1
	// algorithmAESGCMHKDF is AES256-GCM-HKDF with HMAC-SHA256 and 64 KiB
	// segments; the data key is wrapped with AES-256-GCM.
	algorithmAESGCMHKDF = 1

	wrappedKeySize = nonceSize + KeySize + tagSize

	// The offsets inside the envelope. Numbers are big endian.
	offVersion    = 4
	offAlgorithm  = 5
	offClass      = 6
	offKeyVersion = 8
	offProject    = 12
	offWrapped    = 28
	offZeros      = offWrapped + wrappedKeySize
)

var magic = []byte("ELOE")

// Header is the first HeaderSize bytes of an object: the envelope and the header
// of the Tink stream. It holds no secret, only a wrapped data key, so it may be
// cached. Nothing in it is authenticated until Open and a read succeed.
type Header struct{ raw [HeaderSize]byte }

// HasMagic reports whether prefix starts like an encrypted object. Four bytes
// are enough. A user file can start the same way, so this is only a hint.
func HasMagic(prefix []byte) bool { return bytes.HasPrefix(prefix, magic) }

// ParseHeader reads the header from the start of an object. More bytes than
// HeaderSize are ignored. Bytes that do not start with the magic, also fewer
// than four, are ErrNotEncrypted.
func ParseHeader(prefix []byte) (Header, error) {
	var h Header
	if !HasMagic(prefix) {
		return h, ErrNotEncrypted
	}
	if len(prefix) <= offAlgorithm {
		return h, fmt.Errorf("%w: %d bytes", ErrMalformedHeader, len(prefix))
	}
	if v, a := prefix[offVersion], prefix[offAlgorithm]; v != formatVersion || a != algorithmAESGCMHKDF {
		return h, fmt.Errorf("%w: version %d, algorithm %d", ErrUnsupported, v, a)
	}
	if len(prefix) < HeaderSize {
		return h, fmt.Errorf("%w: %d bytes", ErrMalformedHeader, len(prefix))
	}
	copy(h.raw[:], prefix)
	var zeros [EnvelopeSize - offZeros]byte
	switch {
	case !h.KeyRef().Valid():
		return Header{}, fmt.Errorf("%w: no project or key version", ErrMalformedHeader)
	case h.Class() == 0:
		return Header{}, fmt.Errorf("%w: no data class", ErrMalformedHeader)
	case !bytes.Equal(h.raw[offZeros:EnvelopeSize], zeros[:]):
		return Header{}, fmt.Errorf("%w: reserved bytes are set", ErrMalformedHeader)
	case h.raw[EnvelopeSize] != streamHeaderSize:
		return Header{}, fmt.Errorf("%w: stream header length", ErrMalformedHeader)
	}
	return h, nil
}

// KeyRef names the project key that wrapped the data key.
func (h Header) KeyRef() KeyRef {
	return KeyRef{
		Project: objectids.ProjectID(h.raw[offProject:offWrapped]),
		Version: binary.BigEndian.Uint32(h.raw[offKeyVersion:]),
	}
}

// Class is the data class of the object.
func (h Header) Class() DataClass {
	return DataClass(binary.BigEndian.Uint16(h.raw[offClass:]))
}

// Bytes is a copy of the header, for a cache. ParseHeader reads it again.
func (h Header) Bytes() []byte { return bytes.Clone(h.raw[:]) }

func (h *Header) envelope() []byte     { return h.raw[:EnvelopeSize] }
func (h *Header) streamHeader() []byte { return h.raw[EnvelopeSize:] }
func (h *Header) wrappedKey() []byte   { return h.raw[offWrapped:offZeros] }

// newEnvelope is the envelope of a new object without its wrapped data key.
func newEnvelope(ref KeyRef, class DataClass) []byte {
	e := make([]byte, EnvelopeSize)
	copy(e, magic)
	e[offVersion] = formatVersion
	e[offAlgorithm] = algorithmAESGCMHKDF
	binary.BigEndian.PutUint16(e[offClass:], uint16(class))
	binary.BigEndian.PutUint32(e[offKeyVersion:], ref.Version)
	copy(e[offProject:], ref.Project[:])
	return e
}

// wrapAAD is the additional data of the wrapped data key: the envelope without
// the wrapped data key.
func wrapAAD(envelope []byte) []byte {
	aad := make([]byte, 0, EnvelopeSize-wrappedKeySize)
	aad = append(aad, envelope[:offWrapped]...)
	return append(aad, envelope[offZeros:EnvelopeSize]...)
}
