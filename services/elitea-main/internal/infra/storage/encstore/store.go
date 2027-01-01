// Package encstore is the encrypting object store of ADR-0063: a decorator
// around a storage.ObjectStore that encrypts the private classes of content
// before they reach the bucket, and decrypts them for the caller.
//
// Where it sits. The decorator is OUTSIDE the second copies of the GUID switch
// (guidnames) and the instruments, so both names of an object hold the same
// encrypted bytes and a copy of a name needs no key. Only elitea-main builds it,
// so only elitea-main holds a key: the worker, the sandbox and the browser get
// plaintext through the existing paths, never a key.
//
// What it decides. policy.go says, per logical bucket and platform scope,
// whether the content is encrypted, public, a cache or deferred to a later
// story. A name on no list is encrypted.
//
// Rules that hold for every method:
//
//   - Reading does not depend on the setting. An object that starts with the
//     envelope is decrypted, and a plain object is read as it is, so objects
//     written before stay readable.
//   - The project comes from the reference that the caller built for the project
//     it authorised, never from the object. An envelope that names another
//     project is refused, and a signal is raised.
//   - A wrong or missing key is an error. The store never answers the stored
//     bytes in its place, an empty object, or a rewrite.
//   - No key, no new object: a write that cannot get the key writes nothing.
//   - No presigned address and no client multipart upload for private content.
//   - A copy inside the store keeps the encrypted bytes only when both names are
//     of the same project and class. Any other copy is made by the caller through
//     Get and Put, so it is decrypted and encrypted again under the key of the
//     destination.
package encstore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectmetrics"
)

// minStored is the shortest stored length of an encrypted object: the header and
// the tag of its one segment.
const minStored = objcrypt.HeaderSize + 16

// DefaultHeaderCache is how many headers the store remembers by object name and
// ETag. A header holds only a wrapped data key.
const DefaultHeaderCache = 10_000

// Keys is where the store gets the project keys: *objectkeys.Store.
type Keys interface {
	// ForWrite gives the active key of the project and makes the first one. The
	// caller destroys the key after use.
	ForWrite(ctx context.Context, project objectids.ProjectID) (*objcrypt.ProjectKey, error)
	// ForRead gives the key version that an object names. It never makes a key.
	ForRead(ctx context.Context, project objectids.ProjectID, version uint32) (*objcrypt.ProjectKey, error)
}

// Signals receives the security signal of a refused object. It must not block.
type Signals interface {
	// Refused is told the project that the caller is authorised for (not the one the
	// object names), the class, and the reason. It never gets a key or a name.
	// suppressed is how many refusals of the same project, class and reason were
	// held back by the rate limit since the last one that was sent.
	Refused(ctx context.Context, project objectids.ProjectID, class objcrypt.DataClass, reason string, suppressed int)
}

// Options configure a Store.
type Options struct {
	// EncryptWrites: new objects of the private classes are encrypted. Without
	// it they are written as before. Reads always decrypt.
	EncryptWrites bool
	// ReadOnly: with EncryptWrites false, a new object of a private class is
	// refused (ErrWritesRefused) and not written in plain text. It is the state of
	// an installation that has project keys while the setting is off: encrypted
	// files are still read, and nothing new is written beside them without an
	// operator having decided it.
	ReadOnly bool
	// Signals receives the refusals that are signals. Nil sends none.
	Signals Signals
	// HeaderCache is the number of remembered headers; zero is the default.
	HeaderCache int
	// KeysExist says whether the installation has any project key. It lets a
	// store that does not encrypt (the setting is off) skip the read of the start
	// of an object for a size, a list or a range: with no key, no object is
	// encrypted, and the reads cost what they cost before. Nil means that keys may
	// exist, and every such read looks at the start of the object. It must say
	// true when it cannot tell, and once it says true it keeps saying it
	// (objectkeys.Census): another replica that is switched on may make the first
	// key at any time. A whole read looks at the start of the object in the same
	// request and never needs it. It is used only for what is shown (a size in a
	// list or a Stat) and never to decide whether bytes are served: a range read, a
	// presigned address and a copy always look, because for those an answer taken
	// from a stale "no key" would give the stored bytes of an encrypted object. In
	// the up to 30 seconds after another replica writes the first encrypted file, a
	// list or a Stat on this replica shows the stored size of that file, which is
	// longer by the header and the tags, and a read decrypts or is refused.
	KeysExist func(ctx context.Context) bool
}

// Store is the encrypting object store. It is safe for concurrent use.
type Store struct {
	inner   storage.ObjectStore
	keys    Keys
	options Options
	headers *headerCache
	signals *signalLimit
}

var (
	_ storage.ObjectStore                  = (*Store)(nil)
	_ storage.ObjectCopier                 = (*Store)(nil)
	_ storage.RefCapabilities              = (*Store)(nil)
	_ storage.DefaultEncryptionVerifier    = (*Store)(nil)
	_ storage.RetentionLifecycleConfigurer = (*Store)(nil)
)

// New builds the store over inner. Keys are required when writes are encrypted
// and also to read an encrypted object, so they are always required.
func New(inner storage.ObjectStore, keys Keys, options Options) (*Store, error) {
	if inner == nil || keys == nil {
		return nil, errors.New("encstore: an object store and a key source are required")
	}
	if options.HeaderCache == 0 {
		options.HeaderCache = DefaultHeaderCache
	}
	return &Store{inner: inner, keys: keys, options: options, headers: newHeaderCache(options.HeaderCache), signals: newSignalLimit()}, nil
}

// Unwrap answers the store below.
func (s *Store) Unwrap() storage.ObjectStore { return s.inner }

// Below answers the store under every encrypting layer of store. A job that only
// lists and deletes (the purge of a deleted project) uses it: it needs no key, it
// must not read the start of every object, and an object with a bad header must
// not stop it.
func Below(store storage.ObjectStore) storage.ObjectStore {
	for {
		layer, ok := store.(*Store)
		if !ok {
			return store
		}
		store = layer.inner
	}
}

// mayBeEncrypted: an object may be encrypted. False only when the installation
// has no project key and the caller said so.
func (s *Store) mayBeEncrypted(ctx context.Context) bool {
	return s.options.KeysExist == nil || s.options.KeysExist(ctx)
}

// DefaultEncryptionConfirmed forwards to the store below.
func (s *Store) DefaultEncryptionConfirmed(ctx context.Context) (bool, error) {
	return storage.DefaultEncryptionConfirmed(ctx, s.inner)
}

// ConfigureRetentionLifecycle forwards to the store below.
func (s *Store) ConfigureRetentionLifecycle(ctx context.Context) error {
	if configurer, ok := s.inner.(storage.RetentionLifecycleConfigurer); ok {
		return configurer.ConfigureRetentionLifecycle(ctx)
	}
	return nil
}

// Capabilities are those of the store below. They are for the whole store, so
// they cannot say that private content has no presigned address: ask
// CapabilitiesFor (storage.CapabilitiesFor) with the reference.
func (s *Store) Capabilities() storage.Capabilities { return s.inner.Capabilities() }

// CapabilitiesFor is what is true for one object. A private object has no
// presigned address, no client multipart upload and no digest of its content.
func (s *Store) CapabilitiesFor(ref storage.ObjectRef) storage.Capabilities {
	caps := s.inner.Capabilities()
	if d := classify(ref); d.treatment == Encrypt {
		caps.ChecksumSHA256 = false
		caps.ServerSideCopy = false
		if s.options.EncryptWrites || s.options.ReadOnly {
			caps.Presign, caps.NativeMultipart = false, false
		}
	}
	return caps
}

// writesRefused: a new object of a private class is not written, because the
// setting is off while project keys exist (Options.ReadOnly).
func (s *Store) writesRefused(d decision) bool {
	return d.treatment == Encrypt && !s.options.EncryptWrites && s.options.ReadOnly
}

func (s *Store) refuse(ctx context.Context, d decision, op, reason string, err error) error {
	objectmetrics.Operation(ctx, d.class.String(), op, objectmetrics.OutcomeRefused)
	if reason != "" {
		objectmetrics.DecryptFailure(ctx, d.class.String(), reason)
	}
	return err
}

func (s *Store) signal(ctx context.Context, d decision, reason string) {
	objectmetrics.DecryptFailure(ctx, d.class.String(), reason)
	// The counter counts every refusal. The signal is sent once per project,
	// class and minute, so one foreign object that is asked for in a loop does not
	// flood the ledger.
	if s.options.Signals != nil {
		if ok, suppressed := s.signals.allow(d.project, d.class, reason, time.Now()); ok {
			s.options.Signals.Refused(ctx, d.project, d.class, reason, suppressed)
		}
	}
}

// Put stores an object. In a private class, with encryption on, the body is
// encrypted while it streams: the length need not be known, and the plaintext is
// never in the bucket.
func (s *Store) Put(ctx context.Context, ref storage.ObjectRef, body io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	d := classify(ref)
	if s.writesRefused(d) {
		return storage.ObjectInfo{}, s.refuse(ctx, d, "put", "", ErrWritesRefused)
	}
	if d.treatment != Encrypt || !s.options.EncryptWrites {
		return s.inner.Put(ctx, ref, body, opts)
	}
	if d.err != nil {
		return storage.ObjectInfo{}, s.refuse(ctx, d, "put", "", fmt.Errorf("%w: %w", ErrNoKey, d.err))
	}
	key, err := s.keys.ForWrite(ctx, d.project)
	if err != nil {
		objectmetrics.DecryptFailure(ctx, d.class.String(), objectmetrics.ReasonKeyUnavailable)
		return storage.ObjectInfo{}, s.refuse(ctx, d, "put", "", fmt.Errorf("%w: %w", ErrNoKey, err))
	}
	defer key.Destroy()
	info, err := s.putEncrypted(ctx, ref, d, key, body, opts)
	outcome := objectmetrics.OutcomeSuccess
	if err != nil {
		outcome = objectmetrics.OutcomeFailure
	}
	objectmetrics.Operation(ctx, d.class.String(), "put", outcome)
	return info, err
}

func (s *Store) putEncrypted(ctx context.Context, ref storage.ObjectRef, d decision, key *objcrypt.ProjectKey, body io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	inner := opts
	inner.ChecksumSHA256 = nil // the digest is of the plaintext; the store would see the ciphertext
	inner.ContentLength = -1
	if opts.ContentLength >= 0 {
		stored, err := objcrypt.StoredLength(opts.ContentLength)
		if err != nil {
			return storage.ObjectInfo{}, err
		}
		inner.ContentLength = stored
	}
	pr, pw := io.Pipe()
	var (
		plain  int64
		encErr error
		done   = make(chan struct{})
	)
	go func() {
		defer close(done)
		encErr = encryptTo(pw, key, d.class, body, opts.ChecksumSHA256, &plain)
		_ = pw.CloseWithError(encErr) // nil is io.EOF for the reader
	}()
	info, err := s.inner.Put(ctx, ref, pr, inner)
	// A store that stopped reading must not leave the encrypting side blocked.
	_ = pr.CloseWithError(io.ErrClosedPipe)
	<-done
	if err != nil {
		if encErr != nil && !errors.Is(encErr, io.ErrClosedPipe) {
			return storage.ObjectInfo{}, encErr // the source failed, and the store only saw a body that broke
		}
		return storage.ObjectInfo{}, err
	}
	if encErr != nil {
		// The store accepted a body that has no end. No reader accepts it, and it
		// must not stay.
		_ = s.inner.Delete(context.WithoutCancel(ctx), ref)
		return storage.ObjectInfo{}, encErr
	}
	info.Size = plain
	info.DigestSHA256 = nil
	if len(opts.ChecksumSHA256) > 0 {
		info.DigestSHA256 = bytes.Clone(opts.ChecksumSHA256) // verified against the plaintext
	}
	return info, nil
}

// encryptTo encrypts body to dst. It does not Close the writer when the body
// fails or does not match its digest: without the end no reader accepts the
// object.
func encryptTo(dst io.Writer, key *objcrypt.ProjectKey, class objcrypt.DataClass, body io.Reader, want []byte, plain *int64) error {
	w, err := objcrypt.NewWriter(dst, key, class)
	if err != nil {
		return err
	}
	src := body
	var sum hash.Hash
	if len(want) > 0 {
		sum = sha256.New()
		src = io.TeeReader(body, sum)
	}
	n, err := io.Copy(w, src)
	*plain = n
	if err != nil {
		return err
	}
	if sum != nil && !bytes.Equal(sum.Sum(nil), want) {
		return fmt.Errorf("%w: the content does not match its SHA-256", storage.ErrPreconditionFailed)
	}
	return w.Close()
}

// readCloser reads from one stream and closes another.
type readCloser struct {
	io.Reader
	io.Closer
	// after runs once when the reader is closed: it destroys the data key.
	after func()
}

// Close closes the stream below and destroys the data key of the object.
func (r *readCloser) Close() error {
	err := r.Closer.Close()
	if r.after != nil {
		r.after()
		r.after = nil
	}
	return err
}

// claimsEncrypted reports a prefix that is an encrypted object, not a file that
// happens to start with the four letters: the byte after the magic is the format
// version, a small number that text never holds there. Such a prefix that does not
// parse is refused and never read as plaintext.
func claimsEncrypted(prefix []byte) bool {
	return objcrypt.HasMagic(prefix) && len(prefix) > 4 && prefix[4] >= 1 && prefix[4] <= 8
}

// Get reads an object, whole or by range. In a private class an encrypted object
// is decrypted, and a range reads and opens only the segments that hold it.
func (s *Store) Get(ctx context.Context, ref storage.ObjectRef, rng *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	d := classify(ref)
	if d.treatment != Encrypt {
		return s.inner.Get(ctx, ref, rng)
	}
	if d.err != nil {
		return nil, storage.ObjectInfo{}, s.refuse(ctx, d, "get", "", fmt.Errorf("%w: %w", ErrUnreadable, d.err))
	}
	op := "get"
	var (
		body io.ReadCloser
		info storage.ObjectInfo
		err  error
	)
	if rng == nil {
		body, info, err = s.getWhole(ctx, ref, d)
	} else {
		op = "range"
		body, info, err = s.getRange(ctx, ref, d, *rng)
	}
	outcome := objectmetrics.OutcomeSuccess
	if err != nil {
		outcome = objectmetrics.OutcomeFailure
	}
	objectmetrics.Operation(ctx, d.class.String(), op, outcome)
	return body, info, err
}

func (s *Store) getWhole(ctx context.Context, ref storage.ObjectRef, d decision) (io.ReadCloser, storage.ObjectInfo, error) {
	body, info, err := s.inner.Get(ctx, ref, nil)
	if err != nil {
		return nil, storage.ObjectInfo{}, err
	}
	// The start of the object is read here, in the request that reads it: nothing
	// is added. An object that is too short to be encrypted and still starts with
	// the magic of the format is cut off, and is refused, never served.
	reader := bufio.NewReaderSize(body, objcrypt.HeaderSize)
	peek := int(min(info.Size, int64(objcrypt.HeaderSize)))
	prefix, err := reader.Peek(peek)
	if err != nil {
		_ = body.Close()
		return nil, storage.ObjectInfo{}, fmt.Errorf("encstore: read the start of an object: %w", err)
	}
	if !claimsEncrypted(prefix) {
		objectmetrics.PlaintextRead(ctx, d.class.String())
		return &readCloser{Reader: reader, Closer: body}, info, nil
	}
	if info.Size < minStored {
		_ = body.Close()
		return nil, storage.ObjectInfo{}, s.unreadable(ctx, d, objectmetrics.ReasonHeader, objcrypt.ErrMalformedHeader)
	}
	object, err := s.open(ctx, d, prefix)
	if err != nil {
		_ = body.Close()
		return nil, storage.ObjectInfo{}, err
	}
	if _, err := reader.Discard(objcrypt.HeaderSize); err != nil {
		object.Destroy()
		_ = body.Close()
		return nil, storage.ObjectInfo{}, fmt.Errorf("encstore: read the start of an object: %w", err)
	}
	total, err := objcrypt.PlaintextLength(info.Size)
	if err != nil {
		object.Destroy()
		_ = body.Close()
		return nil, storage.ObjectInfo{}, s.unreadable(ctx, d, objectmetrics.ReasonTag, err)
	}
	plain, err := object.NewReader(reader)
	if err != nil {
		object.Destroy()
		_ = body.Close()
		return nil, storage.ObjectInfo{}, s.unreadable(ctx, d, objectmetrics.ReasonTag, err)
	}
	info.Size, info.TotalSize, info.DigestSHA256 = total, total, nil
	return &readCloser{Reader: s.watch(ctx, d, plain), Closer: body, after: object.Destroy}, info, nil
}

func (s *Store) getRange(ctx context.Context, ref storage.ObjectRef, d decision, rng storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	stat, err := s.inner.Stat(ctx, ref)
	if err != nil {
		return nil, storage.ObjectInfo{}, err
	}
	if stat.Size < minStored {
		return s.shortRange(ctx, ref, d, stat, rng)
	}
	header, encrypted, err := s.headerOf(ctx, ref, d, stat, false)
	if err != nil {
		return nil, storage.ObjectInfo{}, err
	}
	if !encrypted {
		objectmetrics.PlaintextRead(ctx, d.class.String())
		return s.inner.Get(ctx, ref, &rng)
	}
	object, err := s.open(ctx, d, header.Bytes())
	if err != nil {
		return nil, storage.ObjectInfo{}, err
	}
	total, err := objcrypt.PlaintextLength(stat.Size)
	if err != nil {
		object.Destroy()
		return nil, storage.ObjectInfo{}, s.unreadable(ctx, d, objectmetrics.ReasonTag, err)
	}
	start, end := rng.Start, rng.End
	if end < 0 || end >= total {
		end = total - 1
	}
	if start < 0 || start > end+1 || (total > 0 && start >= total) {
		object.Destroy()
		return nil, storage.ObjectInfo{}, fmt.Errorf("encstore: %w", objcrypt.ErrRange)
	}
	length := end - start + 1
	span, err := objcrypt.SpanOf(stat.Size, start, length)
	if err != nil {
		object.Destroy()
		return nil, storage.ObjectInfo{}, fmt.Errorf("encstore: %w", err)
	}
	// The object may be replaced between the Stat above and this read. The bytes
	// of the new object then do not open under the header of the old one, and the
	// read fails: it never gives bytes that were not authenticated.
	body, _, err := s.inner.Get(ctx, ref, &storage.ByteRange{Start: span.Offset, End: span.Offset + span.Length - 1})
	if err != nil {
		object.Destroy()
		return nil, storage.ObjectInfo{}, err
	}
	info := stat
	info.Size, info.TotalSize, info.DigestSHA256 = length, total, nil
	return &readCloser{Reader: s.watch(ctx, d, object.NewRangeReader(body, span)), Closer: body, after: object.Destroy}, info, nil
}

// shortRange reads a range of an object that is too short to be encrypted. It
// starts with the magic of the format only when it was cut off, and then it is
// refused: no byte of it is served.
func (s *Store) shortRange(ctx context.Context, ref storage.ObjectRef, d decision, stat storage.ObjectInfo, rng storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	if stat.Size >= 5 {
		start, _, err := s.inner.Get(ctx, ref, &storage.ByteRange{Start: 0, End: stat.Size - 1})
		if err != nil {
			return nil, storage.ObjectInfo{}, err
		}
		prefix, err := io.ReadAll(io.LimitReader(start, stat.Size))
		_ = start.Close()
		if err != nil {
			return nil, storage.ObjectInfo{}, fmt.Errorf("encstore: read the start of an object: %w", err)
		}
		if claimsEncrypted(prefix) {
			return nil, storage.ObjectInfo{}, s.unreadable(ctx, d, objectmetrics.ReasonHeader, objcrypt.ErrMalformedHeader)
		}
	}
	objectmetrics.PlaintextRead(ctx, d.class.String())
	return s.inner.Get(ctx, ref, &rng)
}

// open checks that the envelope names the project and the class that the
// caller is authorised for, gets the key version it names, and opens the data
// key. prefix starts with the header.
func (s *Store) open(ctx context.Context, d decision, prefix []byte) (*objcrypt.Object, error) {
	header, err := objcrypt.ParseHeader(prefix)
	if err != nil {
		return nil, s.unreadable(ctx, d, objectmetrics.ReasonHeader, err)
	}
	if err := s.checkEnvelope(ctx, d, header); err != nil {
		return nil, err
	}
	key, err := s.keys.ForRead(ctx, d.project, header.KeyRef().Version)
	if err != nil {
		objectmetrics.DecryptFailure(ctx, d.class.String(), objectmetrics.ReasonKeyUnavailable)
		return nil, fmt.Errorf("%w: %w", ErrKeyUnavailable, err)
	}
	defer key.Destroy()
	object, err := objcrypt.Open(header, key, d.project, d.class)
	if err != nil {
		return nil, s.unreadable(ctx, d, objectmetrics.ReasonTag, err)
	}
	return object, nil
}

// checkEnvelope refuses an object whose envelope names another project or
// another class than the caller's, and raises a signal. It needs no key.
func (s *Store) checkEnvelope(ctx context.Context, d decision, header objcrypt.Header) error {
	switch {
	case header.KeyRef().Project != d.project:
		s.signal(ctx, d, objectmetrics.ReasonProjectMismatch)
		return fmt.Errorf("%w: %w", ErrObjectKeyMismatch, objcrypt.ErrProjectMismatch)
	case header.Class() != d.class:
		s.signal(ctx, d, objectmetrics.ReasonClassMismatch)
		return fmt.Errorf("%w: %w", ErrObjectKeyMismatch, objcrypt.ErrClassMismatch)
	}
	return nil
}

func (s *Store) unreadable(ctx context.Context, d decision, reason string, cause error) error {
	objectmetrics.DecryptFailure(ctx, d.class.String(), reason)
	return fmt.Errorf("%w: %w", ErrUnreadable, cause)
}

// watch counts the first failure of a read that was cut short or does not
// authenticate. The error is the reader's own and is never replaced by bytes.
func (s *Store) watch(ctx context.Context, d decision, r io.Reader) io.Reader {
	return &watched{Reader: r, onFailure: func() { objectmetrics.DecryptFailure(ctx, d.class.String(), objectmetrics.ReasonTag) }}
}

type watched struct {
	io.Reader
	onFailure func()
	counted   bool
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && !w.counted {
		w.counted = true
		w.onFailure()
	}
	return n, err
}

// cachedHeader is what the store remembers of an object by name and ETag.
type cachedHeader struct {
	encrypted bool
	raw       []byte
}

// headerOf answers whether an object is encrypted and, if it is, its header. It
// reads the start of the object once per name and ETag. A project whose envelope
// names another project is refused here too, so a size or a copy of another
// project's object is not answered.
func (s *Store) headerOf(ctx context.Context, ref storage.ObjectRef, d decision, info storage.ObjectInfo, sizeOnly bool) (objcrypt.Header, bool, error) {
	if info.Size < minStored {
		// Too short to be encrypted. One that starts with the magic of the format was
		// cut off; its start is read, and it is refused (getWhole does the same).
		if info.Size < 5 || (sizeOnly && !s.options.EncryptWrites && !s.mayBeEncrypted(ctx)) {
			return objcrypt.Header{}, false, nil
		}
		start, _, err := s.inner.Get(ctx, ref, &storage.ByteRange{Start: 0, End: info.Size - 1})
		if err != nil {
			return objcrypt.Header{}, false, err
		}
		prefix, err := io.ReadAll(io.LimitReader(start, info.Size))
		_ = start.Close()
		if err != nil {
			return objcrypt.Header{}, false, fmt.Errorf("encstore: read the start of an object: %w", err)
		}
		if claimsEncrypted(prefix) {
			return objcrypt.Header{}, false, s.unreadable(ctx, d, objectmetrics.ReasonHeader, objcrypt.ErrMalformedHeader)
		}
		return objcrypt.Header{}, false, nil
	}
	if sizeOnly && !s.options.EncryptWrites && !s.mayBeEncrypted(ctx) {
		// Only a size is asked for, the setting is off and the installation never
		// had a project key: nothing is encrypted as far as is known, and no request
		// is added.
		return objcrypt.Header{}, false, nil
	}
	cacheKey := ""
	if info.ETag != "" {
		cacheKey = ref.StorageKey("") + "\x00" + info.ETag
		if hit, ok := s.headers.get(cacheKey); ok {
			return s.fromCache(ctx, d, hit)
		}
	}
	body, _, err := s.inner.Get(ctx, ref, &storage.ByteRange{Start: 0, End: objcrypt.HeaderSize - 1})
	if err != nil {
		return objcrypt.Header{}, false, err
	}
	defer func() { _ = body.Close() }()
	raw := make([]byte, objcrypt.HeaderSize)
	if _, err := io.ReadFull(body, raw); err != nil {
		return objcrypt.Header{}, false, fmt.Errorf("encstore: read the start of an object: %w", err)
	}
	found := cachedHeader{encrypted: claimsEncrypted(raw), raw: raw}
	if cacheKey != "" {
		s.headers.put(cacheKey, found)
	}
	return s.fromCache(ctx, d, found)
}

func (s *Store) fromCache(ctx context.Context, d decision, found cachedHeader) (objcrypt.Header, bool, error) {
	if !found.encrypted {
		return objcrypt.Header{}, false, nil
	}
	header, err := objcrypt.ParseHeader(found.raw)
	if err != nil {
		return objcrypt.Header{}, false, s.unreadable(ctx, d, objectmetrics.ReasonHeader, err)
	}
	if err := s.checkEnvelope(ctx, d, header); err != nil {
		return objcrypt.Header{}, false, err
	}
	return header, true, nil
}

// Stat gives the size of the plaintext.
func (s *Store) Stat(ctx context.Context, ref storage.ObjectRef) (storage.ObjectInfo, error) {
	info, err := s.inner.Stat(ctx, ref)
	if err != nil {
		return info, err
	}
	d := classify(ref)
	if d.treatment != Encrypt {
		return info, nil
	}
	if d.err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("%w: %w", ErrUnreadable, d.err)
	}
	_, encrypted, err := s.headerOf(ctx, ref, d, info, true)
	if err != nil || !encrypted {
		return info, err
	}
	total, err := objcrypt.PlaintextLength(info.Size)
	if err != nil {
		return storage.ObjectInfo{}, s.unreadable(ctx, d, objectmetrics.ReasonTag, err)
	}
	info.Size, info.DigestSHA256 = total, nil
	return info, nil
}

// Delete and DeleteBatch need no key: they remove the stored object.
func (s *Store) Delete(ctx context.Context, ref storage.ObjectRef) error {
	return s.inner.Delete(ctx, ref)
}

// DeleteBatch removes the stored objects.
func (s *Store) DeleteBatch(ctx context.Context, refs []storage.ObjectRef) (storage.BatchResult, error) {
	return s.inner.DeleteBatch(ctx, refs)
}

// PresignGet is refused for private content: the address would give the
// ciphertext, and nobody holds the key but Main.
func (s *Store) PresignGet(ctx context.Context, ref storage.ObjectRef, ttl time.Duration) (string, error) {
	// An address of a private object is never given, in any mode: a replica that is
	// off may see an object that another replica wrote encrypted a moment ago, and
	// the address would give its ciphertext. Callers fall back to Main, as they do
	// for a backend that cannot presign.
	if d := classify(ref); d.treatment == Encrypt {
		return "", s.refuse(ctx, d, "presign", "", ErrPresignNotAvailable)
	}
	return s.inner.PresignGet(ctx, ref, ttl)
}

// PresignPut is refused for private content while writes are encrypted: the
// bytes would go to the bucket in plain text.
func (s *Store) PresignPut(ctx context.Context, ref storage.ObjectRef, ttl time.Duration, opts storage.PutOptions) (string, error) {
	if d := classify(ref); d.treatment == Encrypt && (s.options.EncryptWrites || s.options.ReadOnly) {
		return "", s.refuse(ctx, d, "presign", "", ErrPresignNotAvailable)
	}
	return s.inner.PresignPut(ctx, ref, ttl, opts)
}

// StartMultipart is refused for private content while writes are encrypted:
// the parts of a client upload go to the final key.
func (s *Store) StartMultipart(ctx context.Context, ref storage.ObjectRef, opts storage.PutOptions) (storage.UploadID, error) {
	if d := classify(ref); d.treatment == Encrypt && (s.options.EncryptWrites || s.options.ReadOnly) {
		return "", s.refuse(ctx, d, "multipart", "", ErrMultipartNotAvailable)
	}
	return s.inner.StartMultipart(ctx, ref, opts)
}

// PresignPart is refused for private content while writes are encrypted.
func (s *Store) PresignPart(ctx context.Context, ref storage.ObjectRef, id storage.UploadID, part int32, ttl time.Duration) (string, error) {
	if d := classify(ref); d.treatment == Encrypt && (s.options.EncryptWrites || s.options.ReadOnly) {
		return "", s.refuse(ctx, d, "multipart", "", ErrMultipartNotAvailable)
	}
	return s.inner.PresignPart(ctx, ref, id, part, ttl)
}

// CompleteMultipart is refused for private content while writes are encrypted: an
// upload that was started before the setting was switched on would end in a plain
// object.
func (s *Store) CompleteMultipart(ctx context.Context, ref storage.ObjectRef, id storage.UploadID, parts []storage.Part) (storage.ObjectInfo, error) {
	if d := classify(ref); d.treatment == Encrypt && (s.options.EncryptWrites || s.options.ReadOnly) {
		return storage.ObjectInfo{}, s.refuse(ctx, d, "multipart", "", ErrMultipartNotAvailable)
	}
	return s.inner.CompleteMultipart(ctx, ref, id, parts)
}

// AbortMultipart forwards: a stale upload must always be removable.
func (s *Store) AbortMultipart(ctx context.Context, ref storage.ObjectRef, id storage.UploadID) error {
	return s.inner.AbortMultipart(ctx, ref, id)
}

// headerCache remembers headers by object name and ETag.
type headerCache struct {
	mu      sync.Mutex
	size    int
	entries map[string]cachedHeader
}

func newHeaderCache(size int) *headerCache {
	return &headerCache{size: size, entries: map[string]cachedHeader{}}
}

func (c *headerCache) get(key string) (cachedHeader, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	found, ok := c.entries[key]
	return found, ok
}

// put forgets everything when the cache is full: the entries are cheap to read
// again, and this keeps the code too small to be wrong.
func (c *headerCache) put(key string, found cachedHeader) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.size {
		clear(c.entries)
	}
	c.entries[key] = found
}
