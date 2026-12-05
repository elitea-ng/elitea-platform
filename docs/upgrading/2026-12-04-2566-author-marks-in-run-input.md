# Author marks in the run input (#2566, ADR-0058)

**Before you upgrade: upgrade the agent worker before elitea-main, or both
together.** elitea-main now adds two fields to the run input of each
message, attachment and skill that the worker puts in an untrusted envelope.
A worker older than this release refuses a history message whose
`elitea_author` holds them, so in a chat with another participant's message
or a people-only message, every agent run fails with an invalid input error
until the worker is upgraded. Attachments and skills are not affected: an
older worker ignores the new fields there.

**What changes.**

- elitea-main computes, for each run, `record` (the id of the source record:
  the message, the message a file was sent with, or the skill version) and
  `author_is_actor` (the author is the user who asked). It sends them with
  each history message's author, each attachment marker of the run input
  and each untrusted skill snapshot. Nothing is stored: the same file read
  in another user's run is not that user's own.
- The worker copies both into the envelope header of the message, the
  attachment block and the skill. A tool result and a retrieved chunk get
  neither.
- The worker refuses a malformed value (a `record` with characters outside
  letters, digits, `_`, `-`, `.` and `:`, or longer than 128 bytes, or an
  `author_is_actor` that is not a boolean) as invalid input.

**What stays the same.** The envelope grammar version stays 1: the two
fields were already in it. A trusted skill's snapshot and digest do not
change. The gateway reads the new fields but does not use them to type a
finding yet. No migration.

**What to do.**

1. Upgrade the agent worker.
2. Upgrade elitea-main.
3. To recover from failed runs after upgrading elitea-main first: upgrade
   the worker. Failed runs can be started again.
