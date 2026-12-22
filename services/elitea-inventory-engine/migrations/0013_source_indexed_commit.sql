-- Which commit a source was last indexed at, and when (get_index_status).
--
-- `commit_sha` (0002) is the commit the last COMPLETED run read; a run that
-- starts or fails leaves it alone. Two things said which graph that commit
-- describes only through the row's other columns, and those move with every
-- run: `last_updated` changes when a run starts, and `branch` is the branch
-- of the run that started last. An agent that reads the graph must know the
-- branch and the time of the run that wrote the commit, so those are kept
-- beside it, written in the same statement that writes the commit.
--
--   indexed_at      when the last completed run committed its graph
--   indexed_branch  the branch that run read
--
-- A row that completed before this migration gets the row's own last_updated
-- and branch: a completed row has not changed since it completed, so they
-- are that run's. A row that is not completed keeps both NULL until it
-- completes; its commit_sha (if any) stays as it was.
--
-- 0001 to 0012 are applied and checksummed; they are not edited.

ALTER TABLE inventory_graph.sources
    ADD COLUMN IF NOT EXISTS indexed_at     timestamptz,
    ADD COLUMN IF NOT EXISTS indexed_branch text;

UPDATE inventory_graph.sources
   SET indexed_at = last_updated, indexed_branch = branch
 WHERE status = 'completed' AND commit_sha IS NOT NULL AND indexed_at IS NULL;
