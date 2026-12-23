-- 0268_delegation_grants_second_approver.sql — a delegation grant can require a
-- second approver outside the governed profile (ADR-0039 Amendment 2, A2.9;
-- issue 4134).
--
-- second_approver_required is stamped when the grant is proposed, and carried
-- forward by a re-approval. It is TRUE when the platform setting
-- delegation.require_second_approver was on at that moment, and for a grant of
-- a governed edge. Lowering the setting never relaxes a stamped grant.
--
-- The CHECK is the second line behind the store: an approver who is the
-- proposer is refused by the database as well, whichever code path writes the
-- approval. A grant with no proposer on record (a legacy edge nobody authored)
-- is not constrained here: the store compares the approver with the last author
-- of the calling agent.
--
-- Every existing row reads FALSE: nothing changes on upgrade. Additive and
-- idempotent. No BEGIN/COMMIT.
ALTER TABLE delegation_grants
    ADD COLUMN IF NOT EXISTS second_approver_required boolean NOT NULL DEFAULT false;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'delegation_grants_second_approver_not_proposer'
          AND conrelid = 'delegation_grants'::regclass
    ) THEN
        ALTER TABLE delegation_grants
            ADD CONSTRAINT delegation_grants_second_approver_not_proposer CHECK (
                NOT second_approver_required
                OR proposed_by IS NULL OR approved_by IS NULL OR approved_by <> proposed_by
            );
    END IF;
END
$$;
