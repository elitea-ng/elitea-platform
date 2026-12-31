# Encryption of private files: a setting, start checks and metrics (#4517, ADR-0063)

What changed: a new setting, `ELITEA_OBJECT_ENCRYPTION` (`main.env.ELITEA_OBJECT_ENCRYPTION` in the chart), empty or `off` by default. With `off`, elitea-main writes and reads files exactly as before. With `on`, it encrypts new private files with a key per project (see the next note, 4518). The start checks are new: elitea-main refuses to start when the value is not `off` or `on`, when the setting is `off` but a project key exists, and when it is `on` and the vault key ring cannot open a stored project key. Six metrics (`elitea_objcrypt_*`) are new. There is no migration in this change.

Who is affected: operators who switch the setting on. An installation that leaves it empty sees no change.

What to do: nothing to stay as you are. To switch on, set `ELITEA_OBJECT_ENCRYPTION: "on"` and make sure the vault key ring is configured. Do not switch back to `off` once a project key exists: the start is refused, on purpose, because the files that are encrypted could not be read and new files would silently be written in plain text. Keep the key ring safe and backed up with the database: a project key cannot be opened without it.

Posture and start-up: the access posture page of the console has two new checks, `reserved_named_buckets` (a count of buckets that people made under names that the platform keeps for its own files, such as `icons`, `avatars` and `skill-files`; they still get plain files) and `object_encryption_off`. elitea-main also logs the count of such buckets once at start-up, never their names or projects. Nothing has to be done; move the files of such a bucket to a bucket with another name if they should be encrypted.
