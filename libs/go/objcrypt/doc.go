// Package objcrypt is the format of an encrypted object in object storage
// (ADR-0063): a fixed 128-byte envelope, then an unmodified Tink stream
// (AES256-GCM-HKDF, 64 KiB segments). README.md describes the bytes.
//
// Three keys are involved. A random data key encrypts one object. The project
// key (ProjectKey) wraps the data key, and the wrapped data key is in the
// envelope. A root (RootWrapper) wraps the project keys, which are stored
// outside this package.
//
// What the package promises:
//
//   - A reader never returns a byte that is not authenticated. It opens a whole
//     segment before it gives the first byte of it, and after an error it gives
//     the same error for ever.
//   - An object that was shortened fails when its end is read. A computed length
//     (PlaintextLength) is not a proof that the object is complete.
//   - The caller says which project and which data class it is authorised for.
//     An envelope that names another one is refused before a key is used.
//   - No error carries key material or plaintext, and no key prints itself.
//
// The writer and the sequential reader are Tink's. Tink has no random access,
// so the range reader opens single segments itself, with the segment key and
// the nonces of the documented Tink format. The tests hold both sides together.
package objcrypt
