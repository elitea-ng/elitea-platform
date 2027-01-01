# objcrypt: the format of an encrypted object

`objcrypt` encrypts one object for object storage and reads it back, whole or by
range (ADR-0063). It is a library only: it does no storage, no database and no
network calls. Nothing uses it on a write path yet.

## The keys

1. A **data key**: 32 random bytes for each object. It encrypts the content.
2. A **project key** (`ProjectKey`): 32 random bytes for each project and version.
   It wraps the data keys. The wrapped data key is in the object.
3. A **root** (`RootWrapper`): it wraps the project keys. Main stores the wrapped
   project keys in PostgreSQL.

A new root or a new project key does not change an object that exists.

## The bytes

An object is a fixed envelope of 128 bytes, then an unmodified Tink stream
(AES256-GCM-HKDF, HMAC-SHA256, 64 KiB segments). Numbers are big endian.

| Bytes | Field |
| --- | --- |
| 0-3 | Magic `ELOE` |
| 4 | Format version, `1` |
| 5 | Algorithm, `1`: the stream above, and a data key wrapped with AES-256-GCM |
| 6-7 | Data class (`DataClass`) |
| 8-11 | Version of the project key, 1 or more |
| 12-27 | GUID of the project |
| 28-87 | Wrapped data key: nonce (12), ciphertext (32), tag (16) |
| 88-127 | Zeros. A reader refuses any other value. |
| 128 | Length of the Tink header, `40` |
| 129-160 | HKDF salt |
| 161-167 | Nonce prefix |
| 168- | Segments |

- The additional data of the wrapped data key is the envelope without the wrapped
  data key (bytes 0-27 and 88-127).
- The associated data of the stream is the whole envelope. So a change of any
  envelope byte is found two times.
- The numbers of the data classes are part of the format. Do not change or reuse
  one.
- The numbers 10, 11 and 12 are reserved for other changes. `DataClass.Reserved`
  reports them, no list holds them and a writer refuses them. Do not use them.

## Segments and lengths

Segment `k` is the stored bytes from `k * 65536` to `(k + 1) * 65536`. The header
takes the start of segment 0. Each segment ends with a tag of 16 bytes, so
segment 0 holds 65,352 bytes of plaintext and each other segment holds 65,520.
An empty object has one empty segment.

For a stored length `C` there are `n = ceil(C / 65536)` segments, and
`C - 168 - 16 * n` bytes of plaintext (`PlaintextLength`). The length is not
stored, so an upload of unknown length needs one pass.

The computed length is not a proof. The last segment has a flag in its nonce, so
an object that was shortened fails when its end is read.

## How to use it

Write:

```go
w, err := objcrypt.NewWriter(dst, key, objcrypt.ClassArtifacts)
// io.Copy(w, plaintext); on an error, give up the upload and do not call Close
err = w.Close()
```

`Close` says that the plaintext is complete. An object without it never opens to
its end.

Read a range:

```go
header, err := objcrypt.ParseHeader(first168Bytes)
key := keyOf(header.KeyRef().Version) // the key of the project of the REQUEST
object, err := objcrypt.Open(header, key, project, class)
span, err := objcrypt.SpanOf(storedLength, offset, length)
// fetch span.Length stored bytes from span.Offset
r := object.NewRangeReader(storedRange, span)
```

`project` and `class` come from the request or the job that was authorised. Never
take them from the header or from the name of the object. `Object.NewReader` reads
the whole object with Tink's own reader.

## What a reader promises

- It opens a whole segment before it gives the first byte of it. It never gives a
  byte that is not authenticated.
- It repeats its first error. It never says `io.EOF` after a failure.
- `ErrCorrupt` is a changed, reordered or shortened object, or a wrong key. A lost
  connection keeps its own error.
- No error and no format verb shows a key or plaintext.

What it does not find: two objects of one project and one class that changed
places, because the envelope does not hold the name of the object. A caller that
has a digest of the object must compare it.

## Tests

`TestTinkOpensWhatWeWrite` and `TestWeOpenWhatTinkWrites` hold the format to Tink
in both directions. `TestGoldenObjectOpens` pins the bytes. CI runs the fuzz
targets for a short time; to run one longer:

```bash
cd libs/go/objcrypt
go test -run '^$' -fuzz '^FuzzRange$' -fuzztime 5m .
```
