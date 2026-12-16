# Inventory re-reads a file the model failed on, and stops on budget or credential refusals (#3925)

**What changed.** The Inventory engine retries each model call three times.
Before this change, a chunk that still failed was only counted. The file was
recorded with the version that was read, so every later run treated it as
unchanged and never extracted it again, unless you ran `full_rebuild`. A spent
budget (HTTP 402) and a refused credential (HTTP 401 or 403) were retried like
any other error, for every remaining chunk of every file.

- **A file with a failed chunk is not recorded as read.** When the entity or
  fact extraction of any chunk fails after every retry, the file's document
  row gets the version `incomplete` instead of the version read. The row and
  its ACL stay. The next run sees the file as changed: it removes what the file
  contributed and reads it again. The run still completes and commits
  everything else.
- **The run reports the failures.** The run result has two new keys,
  `failed_files` and `failed_chunks`. The markdown result adds a warning line.
  A completed source row keeps `status: completed` and sets `error_message` to
  "Completed with N files failed: the model could not read M chunks after every
  retry. The next run reads them again." The Sources tab shows this under the
  source name. `get_sources_status` labels it `Warning`, not `Error`.
- **Budget and credential refusals stop the run at once.** On HTTP 402, or HTTP
  401 or 403 (or if the model service does not admit the engine's client
  certificate), the engine makes no retry and ends the run as `error`. This
  applies to the model extraction, the relation step, the community labels and
  the embeddings. The message starts with "Ingestion stopped: the project's LLM
  budget is exhausted" (or "your member LLM budget is exhausted") or
  "Ingestion stopped: the model credential was refused", followed by the
  gateway's own error. As with any failed run, nothing is saved, and the graph
  stays as the last completed run left it. Other errors (timeouts, 429, 5xx,
  answers that are not JSON) keep their retries.

**Operators.** You do not need to change configuration, run a migration or
update API clients. The two new result keys are additive. On the first run
after the upgrade, files that an earlier run recorded half-read are not
detected, because their stored version looks complete. To re-extract them,
run a `full_rebuild` once on a source whose earlier runs had model errors.

**Not covered.** If the model relation step fails for a file after its retries,
that file still gets no model relations and is recorded as read. The next run
does not retry the relation step for that file.
