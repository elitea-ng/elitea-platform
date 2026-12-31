package conformance

// The encrypting store (ADR-0063) over each backend that the environment has an
// emulator for: the same bytes, ranges, sizes, lists, copies and deletes that the
// shared suite proves for the plain store, now through encstore. The class of
// every bucket here is the default of a bucket that is on no list: encrypted as
// artifacts.

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore/encstoretest"
)

func TestEncryptedStoreConformance(t *testing.T) {
	ctx := context.Background()
	t.Run("s3", func(t *testing.T) { runEncryptedCases(t, setupS3(t, ctx)) })
	t.Run("azure", func(t *testing.T) { runEncryptedCases(t, setupAzure(t, ctx)) })
	t.Run("gcs", func(t *testing.T) { runEncryptedCases(t, setupGCS(t, ctx)) })
}

func encrypting(t testing.TB, backend storage.ObjectStore) *encstore.Store {
	t.Helper()
	store, err := encstore.New(backend, encstoretest.NewKeys(), encstore.Options{EncryptWrites: true})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func runEncryptedCases(t *testing.T, backend storage.ObjectStore) {
	ctx := context.Background()
	store := encrypting(t, backend)

	// Around the borders of the 64 KiB segments and the empty file.
	for _, size := range []int{0, 1, 65351, 65352, 65353, 65352 + 65520, 300_000} {
		t.Run(fmt.Sprintf("RoundTrip%d", size), func(t *testing.T) {
			target := ref(t, "enc-conf-round", fmt.Sprintf("object-%d.bin", size))
			data := randomBytes(t, size)
			if _, err := store.Put(ctx, target, bytes.NewReader(data), storage.PutOptions{ContentLength: -1}); err != nil {
				t.Fatalf("Put: %v", err)
			}
			raw, _, err := backend.Get(ctx, target, nil)
			if err != nil {
				t.Fatalf("raw Get: %v", err)
			}
			stored, _ := io.ReadAll(raw)
			_ = raw.Close()
			if !objcrypt.HasMagic(stored) {
				t.Fatal("the stored object is not encrypted")
			}
			if size > 100 && bytes.Contains(stored, data[:100]) {
				t.Fatal("plain text is in the bucket")
			}
			info, err := store.Stat(ctx, target)
			if err != nil || info.Size != int64(size) {
				t.Fatalf("Stat = %+v, %v; want size %d", info, err, size)
			}
			body, _, err := store.Get(ctx, target, nil)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			got, err := io.ReadAll(body)
			_ = body.Close()
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("Get returned %d bytes (err %v), want the %d written", len(got), err, size)
			}
		})
	}

	t.Run("RangeReadsAcrossSegments", func(t *testing.T) {
		target := ref(t, "enc-conf-range", "object.bin")
		data := randomBytes(t, 300_000)
		if _, err := store.Put(ctx, target, bytes.NewReader(data), storage.PutOptions{ContentLength: int64(len(data))}); err != nil {
			t.Fatalf("Put: %v", err)
		}
		for _, rng := range []storage.ByteRange{{Start: 0, End: 0}, {Start: 65350, End: 65360}, {Start: 100_000, End: 250_000}, {Start: 299_990, End: -1}} {
			body, info, err := store.Get(ctx, target, &rng)
			if err != nil {
				t.Fatalf("Get %+v: %v", rng, err)
			}
			got, err := io.ReadAll(body)
			_ = body.Close()
			end := rng.End
			if end < 0 || end >= int64(len(data)) {
				end = int64(len(data)) - 1
			}
			if err != nil || !bytes.Equal(got, data[rng.Start:end+1]) || info.Size != end-rng.Start+1 {
				t.Fatalf("range %+v: %d bytes, size %d, err %v", rng, len(got), info.Size, err)
			}
		}
	})

	t.Run("ListShowsPlaintextSizesAndCopyAndDeleteWork", func(t *testing.T) {
		src := ref(t, "enc-conf-list", "a.bin")
		dst := ref(t, "enc-conf-list", "b.bin")
		data := randomBytes(t, 90_000)
		if _, err := store.Put(ctx, src, bytes.NewReader(data), storage.PutOptions{ContentLength: -1}); err != nil {
			t.Fatalf("Put: %v", err)
		}
		page, err := store.List(ctx, storage.ListQuery{Bucket: bucketRef(t, "enc-conf-list")})
		if err != nil || len(page.Objects) != 1 || page.Objects[0].Size != int64(len(data)) {
			t.Fatalf("List = %+v, %v; want one object of %d bytes", page, err, len(data))
		}
		if _, err := store.Copy(ctx, src, dst); err != nil {
			t.Fatalf("Copy: %v", err)
		}
		body, _, err := store.Get(ctx, dst, nil)
		if err != nil {
			t.Fatalf("Get the copy: %v", err)
		}
		got, _ := io.ReadAll(body)
		_ = body.Close()
		if !bytes.Equal(got, data) {
			t.Fatal("the copy does not read as the source")
		}
		if err := store.Delete(ctx, src); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, _, err := store.Get(ctx, src, nil); err == nil {
			t.Fatal("a deleted object still reads")
		}
	})
}

// BenchmarkThroughput measures the encryption alone: a 100 MiB file written and
// read through the store over a memory backend, plain and encrypted. Run it with
// -cpu 1 to see one core. TestEncryptedThroughput does the same over a real
// emulator.
func BenchmarkThroughput(b *testing.B) {
	const size = 100 << 20
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i * 7)
	}
	ctx := context.Background()
	backends := map[string]storage.ObjectStore{"memory": encstoretest.New()}
	for name, plain := range backends {
		for _, mode := range []string{"plain", "encrypted"} {
			var store storage.ObjectStore = plain
			if mode == "encrypted" {
				store = encrypting(b, plain)
			}
			target := ref2(b, "enc-bench-"+name, mode+".bin")
			b.Run(name+"/"+mode+"/put", func(b *testing.B) {
				b.SetBytes(size)
				for range b.N {
					if _, err := store.Put(ctx, target, bytes.NewReader(data), storage.PutOptions{ContentLength: size}); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(name+"/"+mode+"/get", func(b *testing.B) {
				b.SetBytes(size)
				for range b.N {
					body, _, err := store.Get(ctx, target, nil)
					if err != nil {
						b.Fatal(err)
					}
					if _, err := io.Copy(io.Discard, body); err != nil {
						b.Fatal(err)
					}
					_ = body.Close()
				}
			})
		}
	}
}

// TestEncryptedThroughput is the number for the review over a real backend: a 100
// MiB file written and read once, plain and encrypted, on one core. It runs only
// when ELITEA_ENC_THROUGHPUT is set, and logs MB/s.
func TestEncryptedThroughput(t *testing.T) {
	if os.Getenv("ELITEA_ENC_THROUGHPUT") == "" {
		t.Skip("ELITEA_ENC_THROUGHPUT not set")
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	const size = 100 << 20
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, setup := range map[string]func(*testing.T, context.Context) storage.ObjectStore{"s3": setupS3, "azure": setupAzure, "gcs": setupGCS} {
		t.Run(name, func(t *testing.T) {
			backend := setup(t, ctx)
			for _, mode := range []string{"plain", "encrypted"} {
				var store storage.ObjectStore = backend
				if mode == "encrypted" {
					store = encrypting(t, backend)
				}
				target := ref(t, "enc-throughput-"+name, mode+".bin")
				start := time.Now()
				if _, err := store.Put(ctx, target, bytes.NewReader(data), storage.PutOptions{ContentLength: size}); err != nil {
					t.Fatalf("%s put: %v", mode, err)
				}
				put := time.Since(start)
				start = time.Now()
				body, _, err := store.Get(ctx, target, nil)
				if err != nil {
					t.Fatalf("%s get: %v", mode, err)
				}
				n, err := io.Copy(io.Discard, body)
				_ = body.Close()
				if err != nil || n != size {
					t.Fatalf("%s get read %d bytes: %v", mode, n, err)
				}
				get := time.Since(start)
				t.Logf("THROUGHPUT %s %s one core: put %.0f MB/s (%s), get %.0f MB/s (%s)", name, mode,
					float64(size)/1e6/put.Seconds(), put.Round(time.Millisecond), float64(size)/1e6/get.Seconds(), get.Round(time.Millisecond))
			}
		})
	}
}

func ref2(tb testing.TB, logicalBucket, key string) storage.ObjectRef {
	tb.Helper()
	r, err := storage.NewObjectRef(conformanceProjectID, logicalBucket, key)
	if err != nil {
		tb.Fatal(err)
	}
	return r
}
