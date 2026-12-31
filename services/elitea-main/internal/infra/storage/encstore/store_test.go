package encstore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore/encstoretest"
)

var (
	projectA = objectids.ProjectIDFromTestNumber(1)
	projectB = objectids.ProjectIDFromTestNumber(2)
	ctx      = context.Background()
)

type signalLog struct {
	mu      sync.Mutex
	reasons []string
}

func (l *signalLog) Refused(_ context.Context, reason string, _ objcrypt.DataClass) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reasons = append(l.reasons, reason)
}

func (l *signalLog) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.reasons...)
}

type rig struct {
	t       *testing.T
	backend *encstoretest.Store
	keys    *encstoretest.Keys
	signals *signalLog
	on      *encstore.Store
	off     *encstore.Store
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, backend: encstoretest.New(), keys: encstoretest.NewKeys(), signals: &signalLog{}}
	var err error
	r.on, err = encstore.New(r.backend, r.keys, encstore.Options{EncryptWrites: true, Signals: r.signals})
	require.NoError(t, err)
	r.off, err = encstore.New(r.backend, r.keys, encstore.Options{EncryptWrites: false, Signals: r.signals})
	require.NoError(t, err)
	return r
}

func ref(t *testing.T, project objectids.ProjectID, bucket, key string) storage.ObjectRef {
	t.Helper()
	r, err := storage.NewObjectRef(project.String(), bucket, key)
	require.NoError(t, err)
	return r
}

func plainBytes(n int) []byte {
	out := make([]byte, n)
	rnd := rand.New(rand.NewPCG(7, uint64(n)))
	for i := range out {
		out[i] = byte(rnd.Uint32())
	}
	return out
}

func put(t *testing.T, s storage.ObjectStore, r storage.ObjectRef, data []byte, length int64) storage.ObjectInfo {
	t.Helper()
	info, err := s.Put(ctx, r, bytes.NewReader(data), storage.PutOptions{ContentType: "text/plain", ContentLength: length})
	require.NoError(t, err)
	return info
}

func read(t *testing.T, s storage.ObjectStore, r storage.ObjectRef, rng *storage.ByteRange) ([]byte, storage.ObjectInfo) {
	t.Helper()
	body, info, err := s.Get(ctx, r, rng)
	require.NoError(t, err)
	defer func() { require.NoError(t, body.Close()) }()
	data, err := io.ReadAll(body)
	require.NoError(t, err)
	return data, info
}

// Segment 0 holds 65,352 bytes of plaintext and each other one 65,520.
var sizes = []int{0, 1, 65351, 65352, 65353, 65352 + 65520, 65352 + 65520 + 1, 300_000}

func TestPutAndGetRoundTripEveryBucketOfAPrivateClass(t *testing.T) {
	for _, bucket := range []string{"artifacts-of-a-person", "chat-attachments", "code-debug", "wiki-artifacts", "graphs", "reports"} {
		for _, n := range sizes {
			r := newRig(t)
			target := ref(t, projectA, bucket, "dir/file.bin")
			data := plainBytes(n)
			if n > 1 {
				data = append([]byte("a secret that must not be in the bucket "), data...)
			}
			// Unknown length first, then a declared one: both write the same format.
			for _, length := range []int64{-1, int64(len(data))} {
				info := put(t, r.on, target, data, length)
				require.Equal(t, int64(len(data)), info.Size, "%s %d: Put answers the plaintext size", bucket, n)
				stored, ok := r.backend.Raw(target)
				require.True(t, ok)
				require.True(t, objcrypt.HasMagic(stored), "%s %d: the stored object is encrypted", bucket, n)
				require.False(t, r.backend.Contains([]byte("a secret that must not")), "no plaintext in the bucket")
				got, got2 := read(t, r.on, target, nil)
				require.Equal(t, data, got, "%s %d length %d", bucket, n, length)
				require.Equal(t, int64(len(data)), got2.Size)
				require.Equal(t, int64(len(data)), got2.TotalSize)
				st, err := r.on.Stat(ctx, target)
				require.NoError(t, err)
				require.Equal(t, int64(len(data)), st.Size, "Stat says the size of the plaintext")
				require.Nil(t, st.DigestSHA256, "the digest of the ciphertext is not the digest of the file")
			}
		}
	}
}

func TestRangeReadsOpenOnlyTheirSegments(t *testing.T) {
	r := newRig(t)
	target := ref(t, projectA, "artifacts-of-a-person", "big.bin")
	data := plainBytes(65352 + 3*65520 + 1234)
	put(t, r.on, target, data, -1)
	total := int64(len(data))
	for _, rng := range []storage.ByteRange{
		{Start: 0, End: 0}, {Start: 0, End: 99}, {Start: 65351, End: 65352}, {Start: 65352, End: 65352 + 65519},
		{Start: 65352 + 65520, End: 65352 + 2*65520}, {Start: 100, End: -1}, {Start: total - 1, End: total - 1},
		{Start: total - 10, End: total + 500}, {Start: 0, End: -1},
	} {
		end := rng.End
		if end < 0 || end >= total {
			end = total - 1
		}
		got, info := read(t, r.on, target, &rng)
		require.Equal(t, data[rng.Start:end+1], got, "range %+v", rng)
		require.Equal(t, end-rng.Start+1, info.Size, "Size is the length of the range")
		require.Equal(t, total, info.TotalSize, "TotalSize is the size of the plaintext")
	}
	// A range outside the object is an error and not bytes.
	_, _, err := r.on.Get(ctx, target, &storage.ByteRange{Start: total, End: total + 5})
	require.ErrorIs(t, err, objcrypt.ErrRange)
}

func TestAnOldPlainObjectStaysReadable(t *testing.T) {
	r := newRig(t)
	for _, n := range []int{0, 3, 183, 184, 5000} {
		target := ref(t, projectA, "chat-attachments", "old.txt")
		old := plainBytes(n)
		r.backend.Seed(target, old)
		for _, s := range []*encstore.Store{r.on, r.off} {
			got, info := read(t, s, target, nil)
			require.Equal(t, old, got)
			require.Equal(t, int64(n), info.Size)
			st, err := s.Stat(ctx, target)
			require.NoError(t, err)
			require.Equal(t, int64(n), st.Size)
			if n > 10 {
				part, _ := read(t, s, target, &storage.ByteRange{Start: 2, End: 9})
				require.Equal(t, old[2:10], part)
			}
		}
	}
	// A file that merely starts with the four letters is a file.
	target := ref(t, projectA, "chat-attachments", "eloe.txt")
	text := append([]byte("ELOE is a name. "), bytes.Repeat([]byte("x"), 400)...)
	r.backend.Seed(target, text)
	got, _ := read(t, r.on, target, nil)
	require.Equal(t, text, got)
}

func TestOffWritesAsBeforeAndStillReadsEncryptedObjects(t *testing.T) {
	r := newRig(t)
	target := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	data := []byte("same bytes as before")
	put(t, r.off, target, data, int64(len(data)))
	stored, _ := r.backend.Raw(target)
	require.Equal(t, data, stored, "off stores exactly the bytes it was given")
	require.Zero(t, r.keys.Count(), "off makes no key")

	enc := ref(t, projectA, "artifacts-of-a-person", "g.txt")
	put(t, r.on, enc, data, -1)
	got, _ := read(t, r.off, enc, nil)
	require.Equal(t, data, got, "an encrypted object is decrypted whatever the setting")
}

func TestWhatIsNotPrivateIsStoredAsBefore(t *testing.T) {
	r := newRig(t)
	data := []byte("not private")
	for _, bucket := range []string{"icons", "avatars", "agent-media", "skill-files", "index-artifacts", "elitea-system", "elitea-workspaces", "elitea-workspaces-ab12"} {
		target := ref(t, projectA, bucket, "x")
		put(t, r.on, target, data, -1)
		stored, _ := r.backend.Raw(target)
		require.Equal(t, data, stored, "%s is not encrypted", bucket)
	}
	for _, scope := range []string{"branding", "run-evidence", "code-platform-private", "sandbox-dependencies", "key-shreds"} {
		target, err := storage.NewPlatformObjectRef(scope, projectA.String()+"/x")
		require.NoError(t, err)
		put(t, r.on, target, data, -1)
		stored, _ := r.backend.Raw(target)
		require.Equal(t, data, stored, "%s is not encrypted by this story", scope)
	}
	require.Zero(t, r.keys.Count())
}

func TestAnUnknownPlatformScopeIsEncryptedOnlyWithAProjectInItsKey(t *testing.T) {
	r := newRig(t)
	named, err := storage.NewPlatformObjectRef("some-new-scope", projectA.String()+"/f")
	require.NoError(t, err)
	put(t, r.on, named, []byte("private"), -1)
	stored, _ := r.backend.Raw(named)
	require.True(t, objcrypt.HasMagic(stored))
	got, _ := read(t, r.on, named, nil)
	require.Equal(t, []byte("private"), got)

	anonymous, err := storage.NewPlatformObjectRef("some-new-scope", "no-project/f")
	require.NoError(t, err)
	_, err = r.on.Put(ctx, anonymous, bytes.NewReader([]byte("private")), storage.PutOptions{ContentLength: -1})
	require.ErrorIs(t, err, encstore.ErrNoKey, "a write with no project to own a key is refused")
	_, ok := r.backend.Raw(anonymous)
	require.False(t, ok)
}

func TestNoKeyNoNewObject(t *testing.T) {
	r := newRig(t)
	target := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	r.keys.Failure = errors.New("the provider is down")
	_, err := r.on.Put(ctx, target, bytes.NewReader([]byte("x")), storage.PutOptions{ContentLength: -1})
	require.ErrorIs(t, err, encstore.ErrNoKey)
	_, ok := r.backend.Raw(target)
	require.False(t, ok, "nothing is written without a key, also not in plain text")
	require.Zero(t, r.backend.Puts)

	r.keys.Failure = nil
	r.keys.Gone[projectA] = true
	_, err = r.on.Put(ctx, target, bytes.NewReader([]byte("x")), storage.PutOptions{ContentLength: -1})
	require.ErrorIs(t, err, encstore.ErrNoKey, "a project that is gone gets no key")
	require.Zero(t, r.backend.Puts)
}

func TestAMissingOrWrongKeyIsAnErrorAndNeverBytes(t *testing.T) {
	r := newRig(t)
	target := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	data := plainBytes(70_000)
	put(t, r.on, target, data, -1)

	// The key is gone (a deleted project, an unknown version).
	r.keys.Gone[projectA] = true
	for _, rng := range []*storage.ByteRange{nil, {Start: 5, End: 50}} {
		body, _, err := r.on.Get(ctx, target, rng)
		require.ErrorIs(t, err, encstore.ErrKeyUnavailable)
		require.Nil(t, body)
	}
	r.keys.Gone[projectA] = false

	// The provider fails.
	r.keys.Failure = errors.New("the provider is down")
	_, _, err := r.on.Get(ctx, target, nil)
	require.ErrorIs(t, err, encstore.ErrKeyUnavailable)
	r.keys.Failure = nil

	// A changed byte of the content: the read fails, and gives no byte that is not authentic.
	r.backend.Tamper(target, func(b []byte) []byte { b[len(b)-100] ^= 1; return b })
	body, _, err := r.on.Get(ctx, target, nil)
	require.NoError(t, err)
	got, err := io.ReadAll(body)
	require.NoError(t, body.Close())
	require.ErrorIs(t, err, objcrypt.ErrCorrupt)
	require.Less(t, len(got), len(data), "the unauthentic segment was not given out")

	// A shortened object fails at its end.
	put(t, r.on, target, data, -1)
	r.backend.Tamper(target, func(b []byte) []byte { return b[:objcrypt.SegmentSize] })
	body, _, err = r.on.Get(ctx, target, nil)
	if err == nil {
		_, err = io.ReadAll(body)
		_ = body.Close()
	}
	require.Error(t, err)
}

func TestAnEnvelopeOfAnotherProjectIsRefusedAndSignalled(t *testing.T) {
	r := newRig(t)
	mine := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	put(t, r.on, mine, []byte("secret of A, long enough to matter"), -1)
	stored, _ := r.backend.Raw(mine)
	// Somebody with write access to the bucket moves the object to project B.
	theirs := ref(t, projectB, "artifacts-of-a-person", "f.txt")
	r.backend.Seed(theirs, stored)

	for _, rng := range []*storage.ByteRange{nil, {Start: 0, End: 10}} {
		body, _, err := r.on.Get(ctx, theirs, rng)
		require.ErrorIs(t, err, encstore.ErrObjectKeyMismatch)
		require.ErrorIs(t, err, objcrypt.ErrProjectMismatch)
		require.Nil(t, body)
	}
	_, err := r.on.Stat(ctx, theirs)
	require.ErrorIs(t, err, encstore.ErrObjectKeyMismatch)
	require.NotEmpty(t, r.signals.got(), "a security signal is raised")
	require.Equal(t, "project_mismatch", r.signals.got()[0])
	// No key of project B was even asked for: the check needs none.
	require.Zero(t, r.keys.Reads)
}

func TestAnEnvelopeOfAnotherClassIsRefused(t *testing.T) {
	r := newRig(t)
	one := ref(t, projectA, "chat-attachments", "f.txt")
	put(t, r.on, one, []byte("an attachment that is long enough"), -1)
	stored, _ := r.backend.Raw(one)
	other := ref(t, projectA, "code-debug", "f.txt")
	r.backend.Seed(other, stored)
	_, _, err := r.on.Get(ctx, other, nil)
	require.ErrorIs(t, err, objcrypt.ErrClassMismatch)
}

func TestNoPresignedAddressAndNoClientMultipartForPrivateContent(t *testing.T) {
	r := newRig(t)
	private := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	_, err := r.on.PresignGet(ctx, private, time.Minute)
	require.ErrorIs(t, err, encstore.ErrPresignNotAvailable)
	require.ErrorIs(t, err, storage.ErrNotSupported)
	_, err = r.on.PresignPut(ctx, private, time.Minute, storage.PutOptions{})
	require.ErrorIs(t, err, encstore.ErrPresignNotAvailable)
	_, err = r.on.StartMultipart(ctx, private, storage.PutOptions{})
	require.ErrorIs(t, err, encstore.ErrMultipartNotAvailable)
	_, err = r.on.PresignPart(ctx, private, "u", 1, time.Minute)
	require.ErrorIs(t, err, encstore.ErrMultipartNotAvailable)
	_, err = r.on.CompleteMultipart(ctx, private, "u", nil)
	require.ErrorIs(t, err, encstore.ErrMultipartNotAvailable)
	require.NoError(t, r.on.AbortMultipart(ctx, private, "u"), "a stale upload can always be aborted")
	require.Zero(t, r.backend.Presigns+r.backend.Multiparts, "the store below was never asked")

	public := ref(t, projectA, "icons", "i.png")
	url, err := r.on.PresignGet(ctx, public, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, url)

	// With writes off, nothing changes for uploads: they are plain, as before.
	_, err = r.off.PresignPut(ctx, private, time.Minute, storage.PutOptions{})
	require.NoError(t, err)
	// A presigned read would hand out ciphertext, off or on.
	_, err = r.off.PresignGet(ctx, private, time.Minute)
	require.ErrorIs(t, err, encstore.ErrPresignNotAvailable)

	require.False(t, storage.CapabilitiesFor(r.on, private).Presign)
	require.False(t, storage.CapabilitiesFor(r.on, private).NativeMultipart)
	require.True(t, storage.CapabilitiesFor(r.on, public).Presign)
	require.True(t, storage.CapabilitiesFor(r.off, private).Presign)
}

func TestChecksumIsVerifiedOnThePlaintext(t *testing.T) {
	r := newRig(t)
	target := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	data := plainBytes(150_000)
	sum := sha256.Sum256(data)
	info, err := r.on.Put(ctx, target, bytes.NewReader(data), storage.PutOptions{ContentLength: int64(len(data)), ChecksumSHA256: sum[:]})
	require.NoError(t, err)
	require.Equal(t, sum[:], info.DigestSHA256, "the digest that was verified is the digest of the plaintext")

	wrong := ref(t, projectA, "artifacts-of-a-person", "wrong.txt")
	bad := sha256.Sum256([]byte("another content"))
	_, err = r.on.Put(ctx, wrong, bytes.NewReader(data), storage.PutOptions{ContentLength: int64(len(data)), ChecksumSHA256: bad[:]})
	require.ErrorIs(t, err, storage.ErrPreconditionFailed)
	_, ok := r.backend.Raw(wrong)
	require.False(t, ok, "an object that does not match its digest is not kept")
}

type failingReader struct{ after int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.after <= 0 {
		return 0, errors.New("the source failed")
	}
	n := min(len(p), f.after)
	f.after -= n
	return n, nil
}

func TestASourceThatFailsLeavesNoObject(t *testing.T) {
	r := newRig(t)
	target := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	_, err := r.on.Put(ctx, target, &failingReader{after: 100_000}, storage.PutOptions{ContentLength: -1})
	require.Error(t, err)
	_, ok := r.backend.Raw(target)
	require.False(t, ok, "an object without its end is never kept")

	r.backend.FailPut = errors.New("the store failed")
	_, err = r.on.Put(ctx, target, bytes.NewReader(plainBytes(10)), storage.PutOptions{ContentLength: -1})
	require.ErrorIs(t, err, r.backend.FailPut)
}

func TestCopyKeepsEncryptedBytesOnlyInsideOneProjectAndClass(t *testing.T) {
	r := newRig(t)
	src := ref(t, projectA, "artifacts-of-a-person", "a.txt")
	data := plainBytes(80_000)
	put(t, r.on, src, data, -1)

	same := ref(t, projectA, "artifacts-of-a-person", "b.txt")
	info, err := storage.CopyObject(ctx, r.on, src, same)
	require.NoError(t, err)
	require.Equal(t, int64(len(data)), info.Size)
	got, _ := read(t, r.on, same, nil)
	require.Equal(t, data, got, "a copy inside the project opens under its new name")

	for name, dst := range map[string]storage.ObjectRef{
		"another project": ref(t, projectB, "artifacts-of-a-person", "a.txt"),
		"another class":   ref(t, projectA, "chat-attachments", "a.txt"),
		"a public bucket": ref(t, projectA, "icons", "a.png"),
	} {
		_, err := storage.CopyObject(ctx, r.on, src, dst)
		require.ErrorIs(t, err, storage.ErrNotSupported, name)
		_, ok := r.backend.Raw(dst)
		require.False(t, ok, "%s: nothing was copied", name)
	}
	// A plain source into a private bucket must be encrypted, not copied.
	old := ref(t, projectA, "artifacts-of-a-person", "old.txt")
	r.backend.Seed(old, []byte("plain and old, long enough to be a file of its own, and longer than a header and a tag together, so that it is looked at"))
	_, err = storage.CopyObject(ctx, r.on, old, ref(t, projectA, "artifacts-of-a-person", "new.txt"))
	require.ErrorIs(t, err, storage.ErrNotSupported)

	// The caller falls back to a read and a write: the destination is encrypted under its own project key.
	body, _, err := r.on.Get(ctx, src, nil)
	require.NoError(t, err)
	dst := ref(t, projectB, "artifacts-of-a-person", "a.txt")
	_, err = r.on.Put(ctx, dst, body, storage.PutOptions{ContentLength: -1})
	require.NoError(t, body.Close())
	require.NoError(t, err)
	stored, _ := r.backend.Raw(dst)
	require.True(t, objcrypt.HasMagic(stored))
	h, err := objcrypt.ParseHeader(stored)
	require.NoError(t, err)
	require.Equal(t, projectB, h.KeyRef().Project, "the copy is under the key of the destination")
	got, _ = read(t, r.on, dst, nil)
	require.Equal(t, data, got)
}

func TestListShowsPlaintextSizesAndAsksOncePerETag(t *testing.T) {
	r := newRig(t)
	data := plainBytes(90_000)
	enc := ref(t, projectA, "artifacts-of-a-person", "enc.bin")
	put(t, r.on, enc, data, -1)
	old := ref(t, projectA, "artifacts-of-a-person", "old.bin")
	oldBytes := plainBytes(5000)
	r.backend.Seed(old, oldBytes)
	tiny := ref(t, projectA, "artifacts-of-a-person", "tiny")
	r.backend.Seed(tiny, []byte("ab"))

	bucket, err := storage.NewBucketRef(projectA.String(), "artifacts-of-a-person")
	require.NoError(t, err)
	check := func() {
		page, err := r.on.List(ctx, storage.ListQuery{Bucket: bucket})
		require.NoError(t, err)
		sizes := map[string]int64{}
		for _, o := range page.Objects {
			sizes[o.Key] = o.Size
		}
		require.Equal(t, map[string]int64{"enc.bin": int64(len(data)), "old.bin": 5000, "tiny": 2}, sizes)
	}
	check()
	gets := r.backend.Gets
	check()
	require.Equal(t, gets, r.backend.Gets, "the second list reads no object: the answer is remembered by ETag")

	// A list of the whole project names buckets in the keys.
	root, err := storage.NewProjectRef(projectA.String())
	require.NoError(t, err)
	page, err := r.on.List(ctx, storage.ListQuery{Bucket: root})
	require.NoError(t, err)
	found := map[string]int64{}
	for _, o := range page.Objects {
		found[o.Key] = o.Size
	}
	require.Equal(t, int64(len(data)), found["b/artifacts-of-a-person/o/enc.bin"])
}

func TestNoKeyMaterialInAnError(t *testing.T) {
	r := newRig(t)
	target := ref(t, projectA, "artifacts-of-a-person", "f.txt")
	put(t, r.on, target, plainBytes(1000), -1)
	raw := r.keys.Bytes(objcrypt.KeyRef{Project: projectA, Version: 1})
	require.Len(t, raw, objcrypt.KeySize)
	r.backend.Tamper(target, func(b []byte) []byte { b[200] ^= 1; return b })
	body, _, err := r.on.Get(ctx, target, nil)
	require.NoError(t, err)
	_, err = io.ReadAll(body)
	require.Error(t, err)
	require.NotContains(t, err.Error(), string(raw))
}

func TestTheAllowListRowsArePinned(t *testing.T) {
	project, platform := encstore.Rules()
	require.Equal(t, map[string]encstore.Treatment{
		"chat-attachments": encstore.Encrypt, "code-debug": encstore.Encrypt, "reports": encstore.Encrypt, "tasks": encstore.Encrypt,
		"wiki-artifacts": encstore.Encrypt, "graphs": encstore.Encrypt, "project-backups": encstore.Encrypt,
		"icons": encstore.Public, "avatars": encstore.Public, "agent-media": encstore.Public,
		"skill-files": encstore.Deferred, "index-artifacts": encstore.Deferred, "elitea-workspaces": encstore.Deferred,
		"elitea-system": encstore.Cache,
	}, project)
	require.Equal(t, map[string]encstore.Treatment{
		"branding": encstore.Public, "key-shreds": encstore.Public, "run-evidence": encstore.Deferred,
		"code-platform-private": encstore.Deferred, "sandbox-dependencies": encstore.Deferred, "upgrade-probe": encstore.Cache,
	}, platform)
	for _, name := range []string{"icons", "avatars", "skill-files", "elitea-workspaces", "elitea-workspaces-x"} {
		require.True(t, encstore.PlatformOnlyBucket(name), name)
	}
	for _, name := range []string{"reports", "my-bucket", "chat-attachments", "project-backups"} {
		require.False(t, encstore.PlatformOnlyBucket(name), name)
	}
}
