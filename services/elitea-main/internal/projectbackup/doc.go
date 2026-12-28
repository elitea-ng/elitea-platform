// Package projectbackup is the backup and the restore of a project (issue
// 3920): one archive of the project's definitions and, by choice, its agent
// memory, chats, members, run history and secrets.
//
// The package holds what does not depend on the product code: the format of
// the archive (manifest, entry names, limits), the writer and the hostile-input
// reader, the encrypted container, the scrubber that keeps a credential out of
// the archive, the column registry, the journal of the jobs and the runner that
// claims them. The reading and the writing of the project's objects are
// interfaces (Source and Sink) that the product code implements, so this
// package never imports it.
//
// THE RULES THAT BIND EVERY FILE OF THIS PACKAGE
//
//   - A credential never enters an archive that is not encrypted. Three layers
//     keep it out: the writer builds each document from named columns, the
//     scrubber withholds what looks like a credential (scrub.go), and the
//     canary test plants known secrets in every settable place.
//   - A passphrase, a key and a secret value are never logged, never put in a
//     fault, an audit row or the journal in clear.
//   - An archive is hostile input when it is read: names, sizes, ratio and
//     hashes are checked before a byte is used (reader.go).
//   - A restore always makes new ids, never replaces, and never carries
//     authority.
package projectbackup
