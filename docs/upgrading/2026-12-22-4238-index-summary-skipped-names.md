# The index run summary names the files it left out

What changed: the indexing worker adds up to five document names for each skip reason to its terminal summary (`IndexIngestSummaryV1.skipped_names`, protobuf field 23, an additive field). elitea-main keeps them in the run record of the index history (JSON, no migration) and serves them as `items` of each group of the run report, which the web client already shows with "… and N more". A name loses the query string and fragment of a link (a key with `://`), loses control characters, and is cut to 120 bytes by the worker and 160 by elitea-main. The names of one summary share 8 KiB, so the 64 KiB frame is unchanged in practice. Names are never written to logs. The public API and `v2.yaml` do not change: `items` was already part of the report.

Who is affected: operators who run elitea-main and the worker at different versions during a rollout. An old worker sends no names (the report shows counts only, as before); an old elitea-main ignores the new field. Runs recorded before the upgrade keep counts only.

What to do: nothing. Upgrade the worker and elitea-main in either order.
