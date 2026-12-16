# Inventory re-reads a file the model failed on, and stops on budget or access refusals (#3925)

**What changed.** The Inventory engine retries each model call three times.
Before this change, a chunk that still failed was only counted. The file was
recorded with the version that was read, so every later run treated it as
unchanged and never extracted it again, unless you ran `full_rebuild`. A failed
model relation step was dropped silently in the same way. A spent budget
(HTTP 402) and a refusal (HTTP 401 or 403) were retried like any other error,
for every remaining chunk of every file.

- **A file the model failed on is not recorded as read.** This applies when the
  entity or fact extraction of a chunk, or the file's model relation step, still
  fails after every retry for a passing reason: a timeout, HTTP 429, 5xx, or a
  gateway that cannot be reached. The file's document row then gets the
  version `incomplete` instead of the version read. The row and its ACL stay.
  The next run sees the file as changed: it removes what the file contributed
  and reads it again. The run still completes and commits everything else. A
  failure that would happen again every time (an answer that is not JSON, or a
  request refused with another 4xx) gives nothing, as before. It does not mark
  the file, so an unchanged repository is not re-read on every run.
- **The run reports the failures.** The run result has two new keys,
  `failed_files` and `failed_chunks`. The markdown result adds a warning line.
  A completed source row keeps `status: completed`. In the same transaction as
  the commit, its `error_message` is set to "Completed with N files failed: the
  model failed on part of them after every retry. The next run reads them
  again." The Sources tab shows it as a warning under the source name, and
  `get_sources_status` labels it `Warning`. The new
  `GraphStore::complete_with_warning` has a default that ignores the warning,
  so the desktop SQLite store is unchanged.
- **Budget and access refusals stop the run.** On HTTP 402, HTTP 401 or 403, or
  a client certificate the model service does not admit, the engine makes no
  retry and the run ends as `error`. The message starts with "Ingestion
  stopped:" and then gives the cause: "the project's LLM budget is exhausted",
  "your member LLM budget is exhausted", "the LLM budget or the model
  provider's quota is exhausted" (a 402 without a scope), "the model
  credential was refused" (401), or "the gateway refused access to the model"
  (403, for example a model access policy). The gateway's own error follows.
  - A refusal while files are being read saves nothing, as with any failed run.
  - A refusal after every file was read (in the relation step, the community
    labels or the embeddings) commits what the run read first, marks the files
    whose relations were not read as `incomplete`, and then fails the run with
    a message that says the read files were saved.
  - Other errors keep their retries.

**Operators.** You do not need to change configuration, run a migration or
update API clients. The two new result keys are additive. On the first run
after the upgrade, files that an earlier run recorded half-read are not
detected, because their stored version looks complete. To re-extract them,
run a `full_rebuild` once on a source whose earlier runs had model errors.
