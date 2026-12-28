package projectbackup

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// The encrypted container. The whole archive, manifest included, is the
// plaintext; the clear header holds only the version, the key derivation
// parameters and the salt.
//
//	header (64 bytes)  magic, version, kdf, segment size, threads, time, memory, salt, zeros
//	segment 0 .. n-1   AES-256-GCM of up to 64 KiB plaintext each, 16 bytes tag
//
// The nonce of a segment is its index and a flag that says whether it is the
// last one, and the header is the associated data. A segment that is moved,
// dropped, repeated or changed, an archive that is cut at a segment border, and
// a header that is changed all fail to open. Every segment except the last one
// is full, and the last one is always written, also when it is empty, so the
// end is authenticated.
//
// The key is made with Argon2id from the passphrase and the salt, and then
// separated by a label of its own. It is never the key of a project or of the
// platform. The passphrase is not stored anywhere.
const (
	sealMagic       = "ELBKENC1"
	sealVersion     = 1
	kdfArgon2id     = 1
	segmentLog2     = 16
	segmentSize     = 1 << segmentLog2
	sealTagSize     = 16
	sealHeaderSize  = 64
	saltSize        = 16
	keySize         = 32
	keyLabel        = "elitea.project-backup/segments/v1"
	maxKDFTime      = 10
	maxKDFMemoryKiB = 256 * 1024
	maxKDFThreads   = 16
)

// KDFParams are the Argon2id parameters, stored in the clear header.
type KDFParams struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

// DefaultKDF is what a new archive uses.
var DefaultKDF = KDFParams{Time: 3, MemoryKiB: 64 * 1024, Threads: 4}

func (p KDFParams) valid() bool {
	return p.Time >= 1 && p.Time <= maxKDFTime && p.MemoryKiB >= 8 && p.MemoryKiB <= maxKDFMemoryKiB &&
		p.Threads >= 1 && p.Threads <= maxKDFThreads
}

// Key is the key of one archive: the salt and the parameters that the header
// carries, and the 32 bytes that open it. It prints as nothing.
type Key struct {
	salt   [saltSize]byte
	params KDFParams
	bytes  [keySize]byte
}

func (Key) String() string               { return "projectbackup.Key(redacted)" }
func (Key) GoString() string             { return "projectbackup.Key(redacted)" }
func (k Key) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte("projectbackup.Key(redacted)")) }

// Destroy overwrites the key bytes.
func (k *Key) Destroy() { clear(k.bytes[:]) }

// CheckPassphrase refuses a passphrase that is too short.
func CheckPassphrase(passphrase string) error {
	if utf8.RuneCountInString(passphrase) < MinPassphraseRunes {
		return ErrPassphraseWeak
	}
	return nil
}

// NewKey makes the key of a new archive: a random salt and the passphrase.
func NewKey(passphrase string, params KDFParams) (Key, error) {
	if err := CheckPassphrase(passphrase); err != nil {
		return Key{}, err
	}
	if !params.valid() {
		return Key{}, errors.New("projectbackup: the key derivation parameters are not valid")
	}
	var salt [saltSize]byte
	if _, err := io.ReadFull(rand.Reader, salt[:]); err != nil {
		return Key{}, fmt.Errorf("projectbackup: salt: %w", err)
	}
	return deriveKey(passphrase, salt, params), nil
}

func deriveKey(passphrase string, salt [saltSize]byte, params KDFParams) Key {
	derived := argon2.IDKey([]byte(passphrase), salt[:], params.Time, params.MemoryKiB, params.Threads, keySize)
	mac := hmac.New(sha256.New, derived)
	mac.Write([]byte(keyLabel))
	sub := mac.Sum(nil)
	clear(derived)
	key := Key{salt: salt, params: params}
	copy(key.bytes[:], sub)
	clear(sub)
	return key
}

// Marshal is the form that the journal seals: salt, parameters, key.
func (k Key) Marshal() []byte {
	out := make([]byte, 0, saltSize+9+keySize)
	out = append(out, k.salt[:]...)
	out = binary.BigEndian.AppendUint32(out, k.params.Time)
	out = binary.BigEndian.AppendUint32(out, k.params.MemoryKiB)
	out = append(out, k.params.Threads)
	return append(out, k.bytes[:]...)
}

// ParseKey reads what Marshal wrote.
func ParseKey(data []byte) (Key, error) {
	if len(data) != saltSize+9+keySize {
		return Key{}, errors.New("projectbackup: the stored key is not valid")
	}
	var key Key
	copy(key.salt[:], data[:saltSize])
	key.params = KDFParams{
		Time:      binary.BigEndian.Uint32(data[saltSize:]),
		MemoryKiB: binary.BigEndian.Uint32(data[saltSize+4:]),
		Threads:   data[saltSize+8],
	}
	if !key.params.valid() {
		return Key{}, errors.New("projectbackup: the stored key is not valid")
	}
	copy(key.bytes[:], data[saltSize+9:])
	return key, nil
}

func (k Key) header() []byte {
	h := make([]byte, sealHeaderSize)
	copy(h, sealMagic)
	h[8] = sealVersion
	h[9] = kdfArgon2id
	h[10] = segmentLog2
	h[11] = k.params.Threads
	binary.BigEndian.PutUint32(h[12:], k.params.Time)
	binary.BigEndian.PutUint32(h[16:], k.params.MemoryKiB)
	copy(h[20:], k.salt[:])
	return h
}

// IsSealed reports whether the first bytes of a file are the header of an
// encrypted archive.
func IsSealed(prefix []byte) bool { return bytes.HasPrefix(prefix, []byte(sealMagic)) }

// KeyFromPassphrase derives the key that opens an encrypted archive, from the
// header at its start. A wrong passphrase is only found when a segment is
// opened.
func KeyFromPassphrase(ra io.ReaderAt, passphrase string) (Key, error) {
	salt, params, err := readSealHeader(ra)
	if err != nil {
		return Key{}, err
	}
	if passphrase == "" {
		return Key{}, ErrPassphraseRequired
	}
	return deriveKey(passphrase, salt, params), nil
}

func readSealHeader(ra io.ReaderAt) ([saltSize]byte, KDFParams, error) {
	var salt [saltSize]byte
	header := make([]byte, sealHeaderSize)
	if n, _ := ra.ReadAt(header, 0); n != sealHeaderSize {
		return salt, KDFParams{}, ErrUnreadable
	}
	if !IsSealed(header) || header[8] != sealVersion || header[9] != kdfArgon2id || header[10] != segmentLog2 {
		if IsSealed(header) && header[8] > sealVersion {
			return salt, KDFParams{}, ErrUnsupportedVersion
		}
		return salt, KDFParams{}, ErrUnreadable
	}
	params := KDFParams{
		Threads:   header[11],
		Time:      binary.BigEndian.Uint32(header[12:]),
		MemoryKiB: binary.BigEndian.Uint32(header[16:]),
	}
	if !params.valid() {
		return salt, KDFParams{}, ErrUnreadable
	}
	copy(salt[:], header[20:20+saltSize])
	return salt, params, nil
}

func newSegmentAEAD(key Key) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key.bytes[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func segmentNonce(index uint64, final bool) []byte {
	nonce := make([]byte, 12)
	binary.BigEndian.PutUint64(nonce, index)
	if final {
		nonce[8] = 1
	}
	return nonce
}

// SealedWriter encrypts a stream into the container. Close writes the last
// segment; a stream that is not closed is not a valid archive.
type SealedWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	header []byte
	buf    []byte
	index  uint64
	wrote  bool
	err    error
}

// NewSealedWriter starts an encrypted archive on w with key.
func NewSealedWriter(w io.Writer, key Key) (*SealedWriter, error) {
	aead, err := newSegmentAEAD(key)
	if err != nil {
		return nil, err
	}
	return &SealedWriter{w: w, aead: aead, header: key.header(), buf: make([]byte, 0, segmentSize)}, nil
}

func (s *SealedWriter) start() error {
	if s.wrote {
		return nil
	}
	s.wrote = true
	_, err := s.w.Write(s.header)
	return err
}

func (s *SealedWriter) flush(final bool) error {
	if err := s.start(); err != nil {
		return err
	}
	sealed := s.aead.Seal(nil, segmentNonce(s.index, final), s.buf, s.header)
	s.index++
	s.buf = s.buf[:0]
	_, err := s.w.Write(sealed)
	return err
}

// Write buffers p. A full buffer is written only when more data follows, so the
// last segment can be marked.
func (s *SealedWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	written := 0
	for len(p) > 0 {
		if len(s.buf) == segmentSize {
			if s.err = s.flush(false); s.err != nil {
				return written, s.err
			}
		}
		room := segmentSize - len(s.buf)
		take := min(room, len(p))
		s.buf = append(s.buf, p[:take]...)
		p = p[take:]
		written += take
	}
	return written, nil
}

// Close writes the last segment, which may be empty.
func (s *SealedWriter) Close() error {
	if s.err != nil {
		return s.err
	}
	if err := s.flush(true); err != nil {
		s.err = err
		return err
	}
	s.err = errSealedClosed
	return nil
}

var errSealedClosed = errors.New("projectbackup: the sealed writer is closed")

// SealedReader gives random access to the plaintext of an encrypted archive.
// Call Verify first: it opens every segment in order, so a file that is cut,
// changed or reordered is refused before any byte is used.
type SealedReader struct {
	ra         io.ReaderAt
	aead       cipher.AEAD
	header     []byte
	segments   int64
	lastCipher int64
	plainSize  int64
	cacheIndex int64
	cache      []byte
}

// OpenSealed prepares the reader. size is the size of the encrypted file.
func OpenSealed(ra io.ReaderAt, size int64, key Key) (*SealedReader, error) {
	salt, params, err := readSealHeader(ra)
	if err != nil {
		return nil, err
	}
	if salt != key.salt || params != key.params {
		return nil, ErrPassphraseWrong
	}
	body := size - sealHeaderSize
	if body < sealTagSize {
		return nil, ErrUnreadable
	}
	full := int64(segmentSize + sealTagSize)
	segments := (body + full - 1) / full
	last := body - (segments-1)*full
	if last < sealTagSize || last > full {
		return nil, ErrUnreadable
	}
	aead, err := newSegmentAEAD(key)
	if err != nil {
		return nil, err
	}
	return &SealedReader{
		ra: ra, aead: aead, header: key.header(), segments: segments, lastCipher: last,
		plainSize: (segments-1)*segmentSize + (last - sealTagSize), cacheIndex: -1,
	}, nil
}

// Size is the size of the plaintext.
func (s *SealedReader) Size() int64 { return s.plainSize }

func (s *SealedReader) segment(index int64) ([]byte, error) {
	if index == s.cacheIndex {
		return s.cache, nil
	}
	full := int64(segmentSize + sealTagSize)
	length := full
	if index == s.segments-1 {
		length = s.lastCipher
	}
	buf := make([]byte, length)
	n, err := s.ra.ReadAt(buf, sealHeaderSize+index*full)
	if int64(n) != length && !(err == io.EOF && int64(n) == length) {
		return nil, ErrUnreadable
	}
	plain, err := s.aead.Open(nil, segmentNonce(uint64(index), index == s.segments-1), buf, s.header)
	if err != nil {
		if index == 0 {
			return nil, ErrPassphraseWrong
		}
		return nil, ErrUnreadable
	}
	s.cacheIndex, s.cache = index, plain
	return plain, nil
}

// Verify opens every segment once.
func (s *SealedReader) Verify() error {
	for index := int64(0); index < s.segments; index++ {
		if _, err := s.segment(index); err != nil {
			return err
		}
	}
	return nil
}

// ReadAt reads plaintext. It implements io.ReaderAt.
func (s *SealedReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, ErrUnreadable
	}
	read := 0
	for read < len(p) {
		position := off + int64(read)
		if position >= s.plainSize {
			return read, io.EOF
		}
		plain, err := s.segment(position / segmentSize)
		if err != nil {
			return read, err
		}
		within := position % segmentSize
		read += copy(p[read:], plain[within:])
	}
	return read, nil
}
