import { importTeam, planTeamImportSetup } from '@/shared/api/generated/applications/applications';
import type { TeamImportDeclared, TeamImportRequest, TeamImportSetup, TeamImportSetupPlan, TeamImportSetupResult } from '@/shared/api/generated/model';

import type { EntityExportDocument, ImportOutcome } from './lifecycleApi';

/** The team a team import creates, beside the agents (issue 3010). */
export interface TeamImportTeamBody {
  readonly name: string;
  readonly description: string;
  readonly floor_policy?: string | undefined;
  readonly lead?: string | undefined;
  readonly members: readonly string[];
  /** The author's suggestions for the setup step (#4113). The server reads them and never applies one. */
  readonly setup?: TeamImportDeclared | undefined;
}

function requestOf(document: EntityExportDocument, team: TeamImportTeamBody, setup?: TeamImportSetup): TeamImportRequest {
  return {
    team: {
      name: team.name,
      description: team.description,
      members: [...team.members],
      ...(team.floor_policy === undefined ? {} : { floor_policy: team.floor_policy }),
      ...(team.lead === undefined ? {} : { lead: team.lead }),
      ...(team.setup === undefined ? {} : { setup: team.setup }),
    },
    applications: document.applications ?? [],
    toolkits: document.toolkits ?? [],
    skills: document.skills ?? [],
    ...(setup === undefined ? {} : { setup }),
  } as unknown as TeamImportRequest;
}

interface Envelope<T> {
  readonly data: T;
  readonly status: number;
}

/**
 * Posts a team zip's document to the team import: every agent and the team
 * in one transaction, all or nothing. A refusal (a taken name, a missing
 * toolkit, an entity the server could not write) arrives as an
 * `EliteaApiError` whose body carries the server's sentence; nothing of the
 * team was kept. `eliteaFetch` resolves the `{data, status}` envelope, so the
 * body is read through `.data`.
 *
 * `setup` holds the choices the person made in the setup step (#4113). It is
 * the only place an approval of the delegation grants can come from.
 */
export async function importTeamDocument(
  projectId: string,
  document: EntityExportDocument,
  team: TeamImportTeamBody,
  setup?: TeamImportSetup,
): Promise<ImportOutcome> {
  const envelope = (await importTeam(projectId, requestOf(document, team, setup))) as unknown as Envelope<Record<string, unknown>>;
  return {
    status: envelope.status,
    result: envelope.data['result'],
    errors: envelope.data['errors'],
    setup: envelope.data['setup'] as TeamImportSetupResult | undefined,
  };
}

/** What the setup step shows for a team document: a read, nothing is written. */
export async function planTeamSetup(projectId: string, document: EntityExportDocument, team: TeamImportTeamBody): Promise<TeamImportSetupPlan> {
  const envelope = (await planTeamImportSetup(projectId, requestOf(document, team))) as unknown as Envelope<TeamImportSetupPlan>;
  return envelope.data;
}
