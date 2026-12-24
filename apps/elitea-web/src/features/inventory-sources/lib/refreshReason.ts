/**
 * What the Inventory refresh job last decided about a source (issue 4214),
 * as a sentence a person can act on.
 *
 * The job writes ONE of eleven values into the source's `source_configs`
 * entry (`auto_refresh_reason`): three words for the healthy states and twelve
 * registered fault codes (`inventory.refresh_*`, libs/go/faults/registry) for
 * the refusals. A value this build does not know is not shown: a newer server
 * must not make the row print a raw code.
 */
import { t } from '@/shared/i18n';

/** How a decision is shown: a healthy state is muted, a refusal is a warning. */
type RefreshTone = 'ok' | 'refused';

export interface RefreshDecision {
  readonly text: string;
  readonly tone: RefreshTone;
}

function refused(text: string): RefreshDecision {
  return { tone: 'refused', text };
}

/** The refusals about who the refresh runs as and what it reads. */
function accessDecision(reason: string): RefreshDecision | null {
  switch (reason) {
    case 'inventory.refresh_actor_lost_access':
      return refused(
        t(
          'inventory.refresh.actorLostAccess',
          'Refresh refused: the person who switched it on can no longer run Inventory in this project. Switch it on again as someone who can.',
        ),
      );
    case 'inventory.refresh_credential_unavailable':
      return refused(
        t(
          'inventory.refresh.credentialUnavailable',
          'Refresh refused: the source credential cannot be used by the person who switched it on. Share the credential with them or choose another source toolkit.',
        ),
      );
    case 'inventory.refresh_source_unsupported':
      return refused(t('inventory.refresh.sourceUnsupported', 'Refresh refused: only GitHub sources can follow a branch.'));
    case 'inventory.refresh_source_missing':
      return refused(
        t(
          'inventory.refresh.sourceMissing',
          'Refresh refused: the source toolkit is gone or the person who switched it on cannot see it.',
        ),
      );
    case 'inventory.refresh_not_confirmed':
      return refused(
        t(
          'inventory.refresh.notConfirmed',
          'Refresh is waiting for a person: nobody has confirmed it since this source last changed. Switch it on again and save.',
        ),
      );
    case 'inventory.refresh_source_changed':
      return refused(
        t(
          'inventory.refresh.sourceChanged',
          'Refresh stopped: the source toolkit now reads from somewhere else than when it was switched on. Check it, then switch refresh off and on again.',
        ),
      );
    case 'inventory.refresh_host_not_allowed':
      return refused(
        t(
          'inventory.refresh.hostNotAllowed',
          'Refresh refused: this deployment may not read from the repository host of this source. Ask an operator to allow the host.',
        ),
      );
    default:
      return null;
  }
}

/** The refusals about the run and the branch. */
function runDecision(reason: string): RefreshDecision | null {
  switch (reason) {
    case 'inventory.refresh_not_indexed':
      return refused(
        t(
          'inventory.refresh.notIndexed',
          'Refresh waits for a first run. Run the ingestion once yourself; later runs follow the branch.',
        ),
      );
    case 'inventory.refresh_confirmation_required':
      return refused(
        t(
          'inventory.refresh.confirmationRequired',
          'Refresh stopped: this run is above the size that needs your confirmation. Run the ingestion yourself and confirm it, or narrow the scope.',
        ),
      );
    case 'inventory.refresh_branch_unavailable':
      return refused(
        t(
          'inventory.refresh.branchUnavailable',
          'Refresh refused: the branch could not be read from GitHub with this credential.',
        ),
      );
    case 'inventory.refresh_run_failed':
      return refused(
        t(
          'inventory.refresh.runFailed',
          'Refresh stopped: the last runs for this commit failed. It tries again when the branch moves.',
        ),
      );
    case 'inventory.refresh_run_stuck':
      return refused(
        t(
          'inventory.refresh.runStuck',
          'A run of this source has held the graph for far longer than a run takes, so no refresh can start. Ask an operator to check the Inventory engine.',
        ),
      );
    default:
      return null;
  }
}

export function refreshDecision(reason: string): RefreshDecision | null {
  switch (reason) {
    case 'up_to_date':
      return { tone: 'ok', text: t('inventory.refresh.upToDate', 'Up to date with the branch.') };
    case 'running':
      return { tone: 'ok', text: t('inventory.refresh.running', 'A run is in progress; the branch is checked after it.') };
    case 'admitted':
      return { tone: 'ok', text: t('inventory.refresh.admitted', 'The branch moved; a refresh run was started.') };
    default:
      return accessDecision(reason) ?? runDecision(reason);
  }
}

/**
 * How long after its last note the job counts as not checking. The job tells
 * the row the decision when it changes and every thirty minutes otherwise, so
 * ninety minutes is three missed notes: the job is paused, down or behind.
 */
const STALE_AFTER_MS = 90 * 60 * 1000;

/** Whether the job's last note is older than it should be (a note that never came counts). */
export function refreshIsStale(checkedAt: string, now: number): boolean {
  if (checkedAt === '') return true;
  const parsed = Date.parse(checkedAt);
  return Number.isNaN(parsed) || now - parsed > STALE_AFTER_MS;
}
