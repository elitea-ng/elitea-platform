-- 0289_admin_elevation_unreviewed_item.sql — when an elevation moved to the
-- terminal review state unreviewed_no_reviewer (ADR-0059 decision 8,
-- "Posture"; story R2.14b, issue 2607).
--
-- THE GAP. The posture list warns of an elevation that moved to
-- unreviewed_no_reviewer in the last 90 days and that no global administrator
-- has acknowledged. The elevation row records the state but not when it was
-- reached: the move (R2.9b, the review-deadline pass of the reconciler) can
-- come long after the elevation ended, when its last reviewer is suspended or
-- loses the role. An estimate from ended_at could put a recent move outside
-- the window and the check would read clean while it is not.
--
-- THE CHANGE. A new item kind of elitea_auth.admin_elevation_items,
-- `unreviewed`: the move itself, written by the reconciler in the transaction
-- of the move, with created_at the time of the move. At most one per
-- elevation (a unique partial index). It names no person. The item table is
-- append-only already (0283), so the time is never edited afterwards.
--
-- BACKFILL. An elevation already in unreviewed_no_reviewer gets its item now,
-- dated at this migration. The real move was earlier, so the posture list
-- can keep listing it for up to 90 days after the upgrade, longer than its
-- real window, but never for shorter. An acknowledgement ends the listing at once.
--
-- Idempotent: the constraint is dropped before it is added, the index is
-- IF NOT EXISTS and the backfill skips an elevation that has its item.

ALTER TABLE elitea_auth.admin_elevation_items
    DROP CONSTRAINT IF EXISTS admin_elevation_items_kind_known;
ALTER TABLE elitea_auth.admin_elevation_items
    ADD CONSTRAINT admin_elevation_items_kind_known
        CHECK (kind IN ('reviewer', 'reviewer_change', 'review', 'revert', 'note', 'overdue', 'unreviewed'));

-- The move happens once: the review state only moves forward (0269).
CREATE UNIQUE INDEX IF NOT EXISTS admin_elevation_items_one_unreviewed_idx
    ON elitea_auth.admin_elevation_items (elevation_id) WHERE kind = 'unreviewed';

INSERT INTO elitea_auth.admin_elevation_items (elevation_id, kind, created_at)
SELECT elevation.id, 'unreviewed', now()
FROM elitea_auth.admin_elevations elevation
WHERE elevation.review_state = 'unreviewed_no_reviewer'
  AND NOT EXISTS (SELECT 1 FROM elitea_auth.admin_elevation_items item
                  WHERE item.elevation_id = elevation.id AND item.kind = 'unreviewed');
