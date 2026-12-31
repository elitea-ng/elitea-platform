# Worker: streamed text is gathered into fewer frames (#4841)

**What changed.** The agent worker gathers the small pieces of a streamed answer into one output frame after 100 milliseconds or 4096 bytes. New values: `worker.runtime.outputDeltaFlushMillis` (default 100; 10 to 1000, or 0 for one frame per piece) and `worker.runtime.outputDeltaFlushBytes` (default 4096; 512 to 16384). A gathered frame is sent before it is written to the worker's disk spool; the write follows when elitea-main has not acknowledged the frame within 500 milliseconds. New worker metrics: `elitea_worker_output_batches_total`, `elitea_worker_output_batch_bytes` and `elitea_worker_spool_fsync_total`.

**Who is affected.** Every installation with the agent worker. Streamed answers reach the chat in larger steps, about ten times a second at most. An installation that restarts a worker by force (a kill, a node loss) while an answer streams can lose the one frame that was sent and not yet acknowledged; the run is then recovered as a new claim from the last frame elitea-main holds, as before.

**What to do.** Nothing. The chart writes the two settings to the worker's configuration only when they differ from the default, so workers of the earlier version and of this version can run side by side during the upgrade. To keep one frame per piece of text, set `worker.runtime.outputDeltaFlushMillis: 0`.
