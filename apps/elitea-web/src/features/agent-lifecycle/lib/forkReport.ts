import { parseObjectId } from '@elitea/client-core/ids';

import type { ForkOutcome } from '../api/lifecycleApi';

/** What a fork created and what failed, for the "Fork Complete" view (#4951). */
export interface ForkReport {
  /** `agent` or `pipeline` for each created entity, in the order that the server made them. */
  readonly entities: readonly ForkReportEntity[];
  readonly toolkits: readonly ForkReportToolkit[];
  readonly skills: readonly ForkReportItem[];
  /** The toolkits that need their credentials entered again. */
  readonly toolkitsNeedingSetup: number;
  readonly failures: readonly ForkReportFailure[];
  /** The id of the copy of the main entity. Absent when the main entity was not created. */
  readonly copyId: string | undefined;
}

interface ForkReportItem {
  readonly name: string;
}

interface ForkReportEntity extends ForkReportItem {
  readonly kind: 'agent' | 'pipeline';
}

interface ForkReportToolkit extends ForkReportItem {
  readonly needsSetup: boolean;
}

interface ForkReportFailure {
  readonly kind: 'agents' | 'toolkits' | 'skills';
  readonly name: string;
  readonly message: string;
}

type Loose = Record<string, unknown>;

const CHANNELS = ['agents', 'toolkits', 'skills'] as const;

function entries(channels: unknown, key: (typeof CHANNELS)[number]): Loose[] {
  const list = (channels as Loose | undefined)?.[key];
  return Array.isArray(list) ? list.filter((entry): entry is Loose => typeof entry === 'object' && entry !== null) : [];
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

function entityKind(agent: Loose): 'agent' | 'pipeline' {
  const details = agent['version_details'] as Loose | undefined;
  return details?.['agent_type'] === 'pipeline' ? 'pipeline' : 'agent';
}

/** The entity that the user forked, as the client sent it. */
export interface ForkMainEntity {
  /** The source application id. The server writes it to `meta.parent_entity_id` of the copy. */
  readonly id: string;
  readonly name: string;
  /** A skill or a toolkit has no agent in its fork: its copy is the first entry of its own channel. */
  readonly kind?: 'skill' | 'toolkit';
}

function sameText(left: unknown, right: string): boolean {
  return typeof left === 'string' && left.toLowerCase() === right.toLowerCase();
}

/**
 * The copy of the main entity among the created agents. It is found by the
 * source id that the server records on the copy, not by position: when the
 * main entity failed, the first created agent is a nested one. A copy with no
 * recorded source is matched by the name.
 */
function findMainCopy(agents: readonly Loose[], main: ForkMainEntity): Loose | undefined {
  const meta = (agent: Loose): Loose | undefined => (agent['version_details'] as Loose | undefined)?.['meta'] as Loose | undefined;
  const bySource = agents.find((agent) => sameText(meta(agent)?.['parent_entity_id'], main.id));
  if (bySource !== undefined) return bySource;
  return agents.find((agent) => meta(agent)?.['parent_entity_id'] === undefined && agent['name'] === main.name);
}

/** The copy of the main entity: a skill or a toolkit is the first entry of its channel, an agent is found by its source. */
function mainCopy(outcome: ForkOutcome, agents: readonly Loose[], main: ForkMainEntity): Loose | undefined {
  if (main.kind === undefined) return findMainCopy(agents, main);
  return entries(outcome.result, main.kind === 'skill' ? 'skills' : 'toolkits')[0];
}

export function buildForkReport(outcome: ForkOutcome, main: ForkMainEntity): ForkReport {
  const agents = entries(outcome.result, 'agents');
  const toolkits = entries(outcome.result, 'toolkits').map((toolkit) => ({
    name: text(toolkit['name']),
    needsSetup: toolkit['needs_connection'] === true,
  }));
  const failures: ForkReportFailure[] = [];
  for (const kind of CHANNELS) {
    for (const failure of entries(outcome.errors, kind)) {
      failures.push({ kind, name: text(failure['name']), message: text(failure['msg']) });
    }
  }
  return {
    entities: agents.map((agent) => ({ name: text(agent['name']), kind: entityKind(agent) })),
    toolkits,
    skills: entries(outcome.result, 'skills').map((skill) => ({ name: text(skill['name']) })),
    toolkitsNeedingSetup: toolkits.filter((toolkit) => toolkit.needsSetup).length,
    failures,
    copyId: parseObjectId(mainCopy(outcome, agents, main)?.['id']) ?? undefined,
  };
}
