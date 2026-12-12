/**
 * The agents and pipelines an agent uses as tools (#3464). Export writes each
 * as its own file of the zip and names it in the user's file under
 * `nested_agents` (or `nested_pipelines` for a pipeline), by name and, for a
 * version other than `base`, by version. Import reads the names back against
 * the other files of the zip and links each through a `type: application`
 * toolkit entry, the shape the JSON export carries and the server resolves
 * (`settings.import_uuid` / `import_version_uuid`).
 *
 * A name no file of the zip carries is not guessed at: it is named in the
 * summary, and the agent imports without it.
 */
import { t } from '@/shared/i18n';

import { asRecord, newKey, type Front } from './importMarkdown';
import type { NestedRef } from './importTypes';

type Rec = Record<string, unknown>;

const NESTED_KEYS = { nested_agents: 'agents', nested_pipelines: 'pipelines' } as const;

function nonEmpty(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : undefined;
}

/** The `nested_agents` and `nested_pipelines` blocks of one file, for its version `versionKey`. */
export function collectNested(front: Front, owner: string, versionKey: string): NestedRef[] {
  const refs: NestedRef[] = [];
  for (const [key, entity] of Object.entries(NESTED_KEYS)) {
    const list: unknown = front[key];
    if (!Array.isArray(list)) continue;
    for (const raw of list) {
      // The legacy writer and this one write a mapping; a bare name is read as one too.
      const block = typeof raw === 'string' ? { name: raw } : asRecord(raw);
      const name = nonEmpty(block['name']);
      if (name === undefined) continue;
      const version = nonEmpty(block['version']);
      refs.push({ owner, versionKey, name, entity, ...(version === undefined ? {} : { version }) });
    }
  }
  return refs;
}

function versionsOf(entry: Rec): Rec[] {
  return Array.isArray(entry['versions']) ? (entry['versions'] as Rec[]) : [];
}

interface Target {
  readonly appKey: string;
  readonly versionKey: string;
  /** The version the reference named is not in the file: the entry's first version was taken. */
  readonly fellBack: string | undefined;
}

/**
 * The entry a reference names: of the kind its key names, else of any kind
 * (the legacy lists a pipeline under `nested_agents`).
 */
function entryOf(applications: readonly Rec[], ref: NestedRef): Rec | undefined {
  const named = applications.filter((candidate) => candidate['name'] === ref.name);
  return named.find((candidate) => candidate['entity'] === ref.entity) ?? named[0];
}

/** The entry and version a reference names: the version it names (else `base`), else the entry's first version. */
function targetOf(applications: readonly Rec[], ref: NestedRef): Target | undefined {
  const entry = entryOf(applications, ref);
  if (entry === undefined) return undefined;
  const versions = versionsOf(entry);
  const named = versions.find((candidate) => candidate['name'] === (ref.version ?? 'base'));
  const version = named ?? versions[0];
  const appKey = nonEmpty(entry['import_uuid']);
  const versionKey = nonEmpty(version?.['import_version_uuid']);
  if (appKey === undefined || versionKey === undefined) return undefined;
  // Only a version the file NAMED is a loss worth saying; no version key means base or the only one.
  const fellBack = named === undefined && ref.version !== undefined ? (nonEmpty(version?.['name']) ?? 'base') : undefined;
  return { appKey, versionKey, fellBack };
}

function versionsByKey(applications: readonly Rec[]): Map<string, Rec> {
  const byKey = new Map<string, Rec>();
  for (const entry of applications) {
    for (const version of versionsOf(entry)) {
      const key = nonEmpty(version['import_version_uuid']);
      if (key !== undefined) byKey.set(key, version);
    }
  }
  return byKey;
}

export interface ResolvedNested {
  /** One `type: application` toolkit entry per resolved reference. */
  readonly toolkits: Rec[];
  readonly skipped: string[];
}

/**
 * Links each reference to the entry of `applications` it names: a toolkit
 * entry for the document, and a tool reference on the version that uses it
 * (the version objects of `applications` are updated in place).
 */
export function resolveNested(applications: readonly Rec[], refs: readonly NestedRef[]): ResolvedNested {
  const toolkits: Rec[] = [];
  const skipped: string[] = [];
  const versions = versionsByKey(applications);
  for (const ref of refs) {
    const target = targetOf(applications, ref);
    const version = versions.get(ref.versionKey);
    if (target === undefined || version === undefined) {
      skipped.push(
        t('features.agentLifecycle.import.nestedMissing', '{{owner}}: {{name}} (an attached agent or pipeline this file does not carry)', {
          owner: ref.owner,
          name: ref.name,
        }),
      );
      continue;
    }
    if (target.fellBack !== undefined) {
      skipped.push(
        t('features.agentLifecycle.import.nestedVersionMissing', '{{owner}}: {{name}} version {{version}} (not in this file; version {{used}} is attached)', {
          owner: ref.owner,
          name: ref.name,
          version: ref.version,
          used: target.fellBack,
        }),
      );
    }
    const importUuid = newKey('tool');
    toolkits.push({
      entity: 'toolkits',
      import_uuid: importUuid,
      name: ref.name,
      type: 'application',
      settings: { import_uuid: target.appKey, import_version_uuid: target.versionKey },
    });
    const tools: unknown[] = Array.isArray(version['tools']) ? (version['tools'] as unknown[]) : [];
    version['tools'] = [...tools, { import_uuid: importUuid }];
  }
  return { toolkits, skipped };
}
