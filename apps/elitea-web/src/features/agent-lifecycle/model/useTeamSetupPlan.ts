import { useQuery } from '@tanstack/react-query';

import type { TeamImportSetupPlan } from '@/shared/api/generated/model';
import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';

import type { EntityExportDocument } from '../api/lifecycleApi';
import { planTeamSetup, type TeamImportTeamBody } from '../api/teamImportApi';

export type TeamSetupPlanState =
  | { readonly status: 'idle' }
  | { readonly status: 'loading' }
  | { readonly status: 'failed'; readonly message: string }
  | { readonly status: 'ready'; readonly plan: TeamImportSetupPlan };

/**
 * What the setup step shows for a team file (#4113): asked from the server
 * once for the file, because the server alone knows the delegations (it reads
 * them from the members), the credential fields of each toolkit, the models of
 * the project and the platform's caps. A file that is no team, or a page with
 * no project, asks nothing. A plan that cannot be read says so in the server's
 * words and the import stays blocked: a setup the person cannot see is not
 * one they can confirm.
 */
export function useTeamSetupPlan(projectId: string | undefined, document: EntityExportDocument | undefined, team: TeamImportTeamBody | undefined): TeamSetupPlanState {
  const askable = projectId !== undefined && document !== undefined && team !== undefined;
  const query = useQuery({
    queryKey: ['team-import-setup', projectId, team?.name, team?.members, document],
    queryFn: () => planTeamSetup(projectId ?? '', document ?? {}, team ?? { name: '', description: '', members: [] }),
    enabled: askable,
    retry: false,
    staleTime: Infinity,
    gcTime: 0,
  });
  if (!askable) return { status: 'idle' };
  if (query.isError) {
    return { status: 'failed', message: serverErrorMessage(query.error, t('features.agentLifecycle.import.setup.planFailed', 'The setup of this team could not be read.')) };
  }
  if (query.data === undefined) return { status: 'loading' };
  return { status: 'ready', plan: query.data };
}
