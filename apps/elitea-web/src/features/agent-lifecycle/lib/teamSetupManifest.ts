/**
 * The optional `setup` block of a `team.yaml` (issue 4113): what the author
 * suggests for the setup step of the import. A suggestion only. The block
 * never carries an approval, a credential or the model name of an
 * installation, and the import never applies it: the person confirms each
 * choice in the setup step.
 *
 *     setup:
 *       agents:
 *         - agent: agents/implementer.agent.md   # a member
 *           risk_tier: medium                    # low | medium | high | critical
 *           model_capability: reasoning          # reasoning | vision | low_tier | high_tier
 *       toolkits:
 *         - toolkit: GitHub                      # the toolkit's name in the agent files
 *           credential_type: github              # for a type the server cannot read
 *           always_draft: true                   # GitHub only
 *
 * The delegations are not declared: the server reads them from the members.
 */
import type { TeamImportDeclared } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { ImportDocumentError } from './importError';
import { asRecord } from './importMarkdown';

const TIERS: readonly string[] = ['low', 'medium', 'high', 'critical'];
const CAPABILITIES: readonly string[] = ['reasoning', 'vision', 'low_tier', 'high_tier'];

type Tier = NonNullable<NonNullable<NonNullable<TeamImportDeclared['agents']>[number]['risk_tier']>>;
type Capability = NonNullable<NonNullable<NonNullable<TeamImportDeclared['agents']>[number]['model_capability']>>;

/** A suggestion for one member, by the path of its file. */
interface DeclaredAgentRef {
  readonly path: string;
  readonly riskTier: Tier | undefined;
  readonly modelCapability: Capability | undefined;
}

/** A suggestion for one toolkit, by its name. */
interface DeclaredToolkitRef {
  readonly name: string;
  readonly credentialType: string | undefined;
  readonly alwaysDraft: boolean | undefined;
}

export interface TeamSetupRefs {
  readonly agents: readonly DeclaredAgentRef[];
  readonly toolkits: readonly DeclaredToolkitRef[];
}

function text(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : undefined;
}

function listOf(value: unknown, file: string): readonly Record<string, unknown>[] {
  if (value === undefined || value === null) return [];
  if (!Array.isArray(value)) throw badSetup(file);
  return value.map((item) => asRecord(item));
}

function badSetup(file: string): ImportDocumentError {
  return new ImportDocumentError(t('features.agentLifecycle.import.team.badSetup', 'The setup block of {{file}} is not valid.', { file }));
}

function oneOf<T extends string>(value: unknown, allowed: readonly string[], file: string): T | undefined {
  const given = text(value);
  if (given === undefined) return undefined;
  if (!allowed.includes(given)) throw badSetup(file);
  return given as T;
}

/** Reads the `setup` block of the manifest; absent gives `undefined`. */
export function parseSetupBlock(raw: unknown, file: string, resolvePath: (path: string) => string): TeamSetupRefs | undefined {
  if (raw === undefined || raw === null) return undefined;
  if (typeof raw !== 'object' || Array.isArray(raw)) throw badSetup(file);
  const block = asRecord(raw);
  const agents = listOf(block['agents'], file).map((item): DeclaredAgentRef => {
    const path = text(item['agent']);
    if (path === undefined) throw badSetup(file);
    return { path: resolvePath(path), riskTier: oneOf<Tier>(item['risk_tier'], TIERS, file), modelCapability: oneOf<Capability>(item['model_capability'], CAPABILITIES, file) };
  });
  const toolkits = listOf(block['toolkits'], file).map((item): DeclaredToolkitRef => {
    const name = text(item['toolkit']);
    if (name === undefined || (item['always_draft'] !== undefined && typeof item['always_draft'] !== 'boolean')) throw badSetup(file);
    return { name, credentialType: text(item['credential_type']), alwaysDraft: typeof item['always_draft'] === 'boolean' ? item['always_draft'] : undefined };
  });
  return { agents, toolkits };
}

/**
 * The block as the server takes it: each member path became the import uuid of
 * its agent, each toolkit name the import uuid of its entry. A suggestion for
 * something the file does not hold is a mistake in the file, and is refused.
 */
export function resolveSetupBlock(
  refs: TeamSetupRefs | undefined,
  members: ReadonlyMap<string, string>,
  toolkits: readonly { readonly name: string; readonly importUuid: string }[],
  file: string,
): TeamImportDeclared | undefined {
  if (refs === undefined) return undefined;
  const byName = new Map(toolkits.map((toolkit) => [toolkit.name.trim().toLowerCase(), toolkit.importUuid]));
  return {
    agents: refs.agents.map((agent) => {
      const importUuid = members.get(agent.path);
      if (importUuid === undefined) throw badSetup(file);
      return {
        import_uuid: importUuid,
        ...(agent.riskTier === undefined ? {} : { risk_tier: agent.riskTier }),
        ...(agent.modelCapability === undefined ? {} : { model_capability: agent.modelCapability }),
      };
    }),
    toolkits: refs.toolkits.map((toolkit) => {
      const importUuid = byName.get(toolkit.name.toLowerCase());
      if (importUuid === undefined) throw badSetup(file);
      return {
        import_uuid: importUuid,
        ...(toolkit.credentialType === undefined ? {} : { credential_type: toolkit.credentialType }),
        ...(toolkit.alwaysDraft === undefined ? {} : { always_draft: toolkit.alwaysDraft }),
      };
    }),
  };
}
