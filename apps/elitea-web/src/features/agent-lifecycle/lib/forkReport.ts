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
  /** The id of the copy of the main entity: the first one created. */
  readonly copyId: string | undefined;
}

export interface ForkReportItem {
  readonly name: string;
}

export interface ForkReportEntity extends ForkReportItem {
  readonly kind: 'agent' | 'pipeline';
}

export interface ForkReportToolkit extends ForkReportItem {
  readonly needsSetup: boolean;
}

export interface ForkReportFailure {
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

export function buildForkReport(outcome: ForkOutcome): ForkReport {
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
    copyId: agents[0] === undefined ? undefined : (parseObjectId(agents[0]['id']) ?? undefined),
  };
}
