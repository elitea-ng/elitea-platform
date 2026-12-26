import { useMemo, useState } from 'react';

import type { TeamImportSetup, TeamImportSetupPlan } from '@/shared/api/generated/model';

type Tier = 'low' | 'medium' | 'high' | 'critical';
type PlanModel = NonNullable<TeamImportSetupPlan['agents'][number]['models']>[number];

/** A credential the person picked for one field of a toolkit. */
interface CredentialChoice {
  readonly eliteaTitle: string;
  readonly isPrivate: boolean;
}

export interface TeamSetupChoices {
  /** The person's explicit act. False until they tick the box. */
  readonly approve: boolean;
  readonly setApprove: (approve: boolean) => void;
  readonly tierOf: (importUuid: string) => Tier;
  readonly setTier: (importUuid: string, tier: Tier) => void;
  readonly modelOf: (importUuid: string) => PlanModel | undefined;
  readonly setModel: (importUuid: string, name: string, projectId: string) => void;
  readonly credentialOf: (importUuid: string, field: string) => CredentialChoice | undefined;
  readonly setCredential: (importUuid: string, field: string, choice: CredentialChoice | undefined) => void;
  readonly draftOf: (importUuid: string) => boolean;
  readonly setDraft: (importUuid: string, on: boolean) => void;
  /** Toolkits that need a credential and have none chosen, by name: the step marks them. */
  readonly missingCredentials: readonly string[];
  /** The body of the import's `setup`: only what the person chose or confirmed. */
  readonly setup: TeamImportSetup;
}

const TIERS: readonly string[] = ['low', 'medium', 'high', 'critical'];

function asTier(value: string | undefined): Tier {
  return TIERS.includes(value ?? '') ? (value as Tier) : 'low';
}

/** The model suggested by capability, the first of the matching ones; none when the file suggests none. */
function suggestedModel(agent: TeamImportSetupPlan['agents'][number]): PlanModel | undefined {
  if (agent.model_capability === undefined) return undefined;
  return agent.models.find((model) => model.matches);
}

/**
 * The choices of the team setup step. The plan holds the defaults (the
 * author's suggestions, prefilled and visible); `overrides` hold what the
 * person changed. Nothing here approves anything by itself: `approve` starts
 * false and only the person's own tick sets it, and it is sent only when the
 * plan says the person may approve or request one.
 *
 * `reused` lists the toolkits of the file the person chose to replace with an
 * existing one: they take no credential here.
 */
export function useTeamSetupChoices(plan: TeamImportSetupPlan | undefined, reused: ReadonlySet<string>): TeamSetupChoices {
  // The tick belongs to the plan it was made for: a different plan, for example after the person replaced a toolkit, starts unticked.
  const [approvedPlan, setApprovedPlan] = useState<TeamImportSetupPlan>();
  const approve = plan !== undefined && approvedPlan === plan;
  const [tiers, setTiers] = useState<Readonly<Record<string, Tier>>>({});
  const [models, setModels] = useState<Readonly<Record<string, { name: string; projectId: string }>>>({});
  const [credentials, setCredentials] = useState<Readonly<Record<string, CredentialChoice | undefined>>>({});
  const [drafts, setDrafts] = useState<Readonly<Record<string, boolean>>>({});

  return useMemo<TeamSetupChoices>(() => {
    const agents = plan?.agents ?? [];
    const toolkits = plan?.toolkits ?? [];
    const mayApprove = plan !== undefined && plan.approval.mode !== 'none';
    const key = (uuid: string, field: string): string => `${uuid}\u0000${field}`;
    const modelOf = (uuid: string): PlanModel | undefined => {
      const agent = agents.find((candidate) => candidate.import_uuid === uuid);
      const chosen = models[uuid];
      if (chosen !== undefined) return agent?.models.find((model) => model.name === chosen.name && model.project_id === chosen.projectId);
      return agent === undefined ? undefined : suggestedModel(agent);
    };
    const tierOf = (uuid: string): Tier => tiers[uuid] ?? asTier(agents.find((agent) => agent.import_uuid === uuid)?.risk_tier);
    const draftOf = (uuid: string): boolean => drafts[uuid] ?? toolkits.find((toolkit) => toolkit.import_uuid === uuid)?.always_draft ?? false;
    const missingCredentials = toolkits
      .filter((toolkit) => !reused.has(toolkit.import_uuid) && toolkit.credential_fields.some((field) => credentials[key(toolkit.import_uuid, field.field)] === undefined))
      .map((toolkit) => toolkit.name);
    const setup: TeamImportSetup = {
      approve_delegations: approve && mayApprove,
      agents: agents.flatMap((agent) => {
        const model = modelOf(agent.import_uuid);
        const tier = tierOf(agent.import_uuid);
        if (model === undefined && tier === 'low') return [];
        return [{ import_uuid: agent.import_uuid, ...(tier === 'low' ? {} : { risk_tier: tier }), ...(model === undefined ? {} : { model: { name: model.name, project_id: model.project_id } }) }];
      }),
      toolkits: toolkits.flatMap((toolkit) => {
        if (reused.has(toolkit.import_uuid)) return [];
        const chosen = toolkit.credential_fields.flatMap((field) => {
          const pick = credentials[key(toolkit.import_uuid, field.field)];
          return pick === undefined ? [] : [{ field: field.field, elitea_title: pick.eliteaTitle, private: pick.isPrivate }];
        });
        const draft = toolkit.supports_always_draft ? { always_draft: draftOf(toolkit.import_uuid) } : {};
        if (chosen.length === 0 && Object.keys(draft).length === 0) return [];
        return [{ import_uuid: toolkit.import_uuid, ...(chosen.length === 0 ? {} : { credentials: chosen }), ...draft }];
      }),
    };
    return {
      approve: approve && mayApprove,
      setApprove: (on) => setApprovedPlan(on ? plan : undefined),
      tierOf,
      setTier: (uuid, tier) => setTiers((current) => ({ ...current, [uuid]: tier })),
      modelOf,
      setModel: (uuid, name, projectId) => setModels((current) => ({ ...current, [uuid]: { name, projectId } })),
      credentialOf: (uuid, field) => credentials[key(uuid, field)],
      setCredential: (uuid, field, choice) => setCredentials((current) => ({ ...current, [key(uuid, field)]: choice })),
      draftOf,
      setDraft: (uuid, on) => setDrafts((current) => ({ ...current, [uuid]: on })),
      missingCredentials,
      setup,
    };
  }, [plan, reused, approve, tiers, models, credentials, drafts]);
}
