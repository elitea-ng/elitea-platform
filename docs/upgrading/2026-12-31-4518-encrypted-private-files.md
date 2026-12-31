# Private files are encrypted when the setting is on (#4518, ADR-0063)

What changed: with `ELITEA_OBJECT_ENCRYPTION=on`, elitea-main encrypts chat attachments, user artifacts, wiki and graph files, reports, tasks, code debug files and project backups before it writes them, with a key per project, and decrypts them when it reads them. Files written before stay readable as they are, and plain and encrypted files can sit in one bucket. The first write of a project makes its key. Ranges of a file (a video in a page, a resumed download) read and check only the parts they need.

A few paths change for private files while the setting is on. There is no presigned download address or direct upload address for them, and no multipart upload by the client: the file goes through elitea-main. A client that asks for such an address gets a clear refusal (the upload grant, and later the multipart answer, follow in a coming change). A copy to another project or another kind of file is read and written again, so it is encrypted with the key of the destination. A write that cannot get a key writes nothing.

Not encrypted by this change: the files of search indexes, skill files, run evidence, workspaces and code frames (each is planned), and icons, avatars, agent pictures, branding files and the platform's own caches (they are not private content). A bucket that a person makes cannot take the name of one of the platform's own buckets (`icons`, `avatars`, `skill-files`, `elitea-workspaces`). A bucket that already has such a name keeps writing in plain text.

Who is affected: operators who set `ELITEA_OBJECT_ENCRYPTION` to `on`. Other installations see no change. A release older than this one cannot read an encrypted file: do not roll back after switching on. The encrypted file is a little longer than the plain one (about 184 bytes and 16 bytes for each 64 KiB), and the size that Elitea reports is the size of the plain file.

What to do: nothing, unless you switch on. Then watch `elitea_objcrypt_decrypt_failures_total`: any value above zero needs a look. Old files are not converted by this change.
