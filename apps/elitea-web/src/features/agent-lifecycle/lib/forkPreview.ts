import type { EntityExportDocument } from '../api/lifecycleApi';

/**
 * What a fork carries, read from the fork document that the dialog fetched.
 * The dialog shows it before the user clicks Fork (#4976, #4953, #4954, #4977).
 */
export interface ForkPreview {
  /** Real toolkits. Their credentials are not copied. */
  readonly toolkits: readonly ForkPreviewToolkit[];
  /** The agents and pipelines that the main entity calls. The fork copies each one. */
  readonly nested: readonly ForkPreviewNested[];
  readonly skills: readonly ForkPreviewSkill[];
  /** The Editor notes of the version that the fork copies, as saved on the server. */
  readonly notes: string;
}

interface ForkPreviewToolkit {
  readonly name: string;
  readonly type: string;
}

interface ForkPreviewNested {
  readonly name: string;
}

interface ForkPreviewSkill {
  /** The `import_uuid` that the versions use to refer to the skill. */
  readonly id: string;
  readonly name: string;
}

/** The type of a toolkit entry that stands for a nested agent or pipeline. */
const NESTED_ENTRY_TYPE = 'application';

/** The type that the server gives a toolkit entry that names none. */
const DEFAULT_TOOLKIT_TYPE = 'custom';

type Loose = Record<string, unknown>;

function records(value: unknown): Loose[] {
  return Array.isArray(value) ? value.filter((entry): entry is Loose => typeof entry === 'object' && entry !== null) : [];
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

export function previewForkDocument(document: EntityExportDocument): ForkPreview {
  const toolkits: ForkPreviewToolkit[] = [];
  const nested: ForkPreviewNested[] = [];
  for (const entry of records(document.toolkits)) {
    if (text(entry['type']) === NESTED_ENTRY_TYPE) {
      nested.push({ name: text(entry['name']) });
    } else {
      toolkits.push({ name: text(entry['name']), type: text(entry['type']) || DEFAULT_TOOLKIT_TYPE });
    }
  }
  const skills = records(document.skills).map((entry, index) => ({
    id: text(entry['import_uuid']) || `skill-${String(index)}`,
    name: text(entry['name']),
  }));
  const version = records(records(document.applications)[0]?.['versions'])[0];
  const meta = version?.['meta'];
  const notes = typeof meta === 'object' && meta !== null ? text((meta as Loose)['notes']) : '';
  return { toolkits, nested, skills, notes };
}

/**
 * The document without the skills the user ticked off: the skill entries and
 * the references of the versions to them. The server copies the skills of the
 * body and attaches the skills that a version names, so a skill that is in
 * neither place is not copied and is not reported as lost.
 */
export function withoutSkills(document: EntityExportDocument, dropped: ReadonlySet<string>): EntityExportDocument {
  if (dropped.size === 0) return document;
  const kept = (entry: unknown, index: number): boolean => {
    const id = text((entry as Loose | undefined)?.['import_uuid']) || `skill-${String(index)}`;
    return !dropped.has(id);
  };
  const applications = (document.applications ?? []).map((application) => {
    const app = application as Loose;
    if (!Array.isArray(app['versions'])) return application;
    const versions = (app['versions'] as unknown[]).map((raw) => {
      const version = raw as Loose;
      if (!Array.isArray(version['skills'])) return raw;
      return { ...version, skills: (version['skills'] as unknown[]).filter((reference) => !dropped.has(text((reference as Loose)['import_uuid']))) };
    });
    return { ...app, versions };
  });
  return {
    ...document,
    applications,
    ...(document.skills === undefined ? {} : { skills: document.skills.filter(kept) }),
  };
}

/** What a fork of one skill or one toolkit shows: no lists, because the entity is the whole fork. */
export const STANDALONE_PREVIEW: ForkPreview = { toolkits: [], nested: [], skills: [], notes: '' };
