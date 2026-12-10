# Artifact toolkit: ranged reads, delete results and bucket creation (#3374, #3375, #3376, #3381)

**What changes.**

- The worker's artifact read request to elitea-main (the
  `elitea.runtime.artifact-read.v1` document inside `ReadArtifact`) gains two
  optional fields, `start_line` and `end_line`. elitea-main cuts that line
  range before it applies the 200,000-character agent read limit. The gRPC
  messages do not change.
- elitea-main's artifact delete now sets `deleted: false` when the name matched
  no file. The delete itself stays idempotent: a missing file is still not an
  error.
- An agent or pipeline whose Artifact toolkit offers `create_new_bucket` (an
  empty tool selection offers every tool) now prepares the same bucket access
  the Office toolkits use, under the run's own credential. A toolkit whose
  selection leaves `create_new_bucket` out does not.
- `create_file` answers the model with a JSON object (`filepath`, `filename`,
  `bucket`, `message`) instead of a sentence.

**Who is affected.** Every deployment that runs the Rust worker.

**What to do.** Deploy elitea-main and the Rust worker from the same release.
elitea-main rejects request fields it does not know, so a new worker talking to
an older elitea-main fails ranged reads (`read_file` with `start_line` or
`end_line`, `read_multiple_files` with `offset`) until elitea-main is updated.
Whole-file reads keep working in either order. Saved prompts that quote the old
`create_file` sentence ("Tell the user by that path") should be updated.
