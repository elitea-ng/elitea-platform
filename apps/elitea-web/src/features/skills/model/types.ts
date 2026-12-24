import type { Skill as GeneratedSkill } from '@/shared/api/generated/model';

export interface SkillPackageFile {
  readonly id?: number;
  readonly path: string;
  readonly path_lower?: string;
  readonly size: number;
  readonly sha256: string;
  readonly content_type: string;
  readonly is_text: boolean;
  readonly created_at?: string;
}

export type SkillFrontmatter = Readonly<Record<string, unknown>>;

export interface SkillRunSettings {
  readonly ignore_project_context?: boolean;
  readonly llm_settings?: Readonly<Record<string, unknown>>;
  readonly [key: string]: unknown;
}

export interface SkillVersion {
  readonly id?: string | number;
  readonly name: string;
  readonly instructions: string;
  readonly tags: readonly string[];
  readonly meta?: Readonly<Record<string, unknown>>;
  /** "draft" or "published" (#249) — a published version is frozen server-side. */
  readonly status?: string;
  readonly created_at?: string;
  /** The version this one was cloned or restored from, if any (#874). */
  readonly parent_version_id?: string;
  /** Whether this is the version named by SkillRecord.default_version_id. */
  readonly is_default?: boolean;
  /**
   * #917/ELITEA-3294 — the version's creator, joined server-side from
   * `skill_versions.author_id` against `public.auth_core__user`
   * (`internal/infra/db/repos/skills.go`'s `getSkillWithVersions`).
   *
   * Read off the wire ahead of the generated `SkillVersion` schema modelling
   * it, exactly as `AgentPipelineVersionOption.author` already is for
   * application versions — see that field's own note for why the field rides
   * on the response instead of rippling a spec edit through two codegens.
   */
  readonly author?: { readonly id?: string; readonly name?: string; readonly email?: string };
  readonly manifest_sha256?: string;
  readonly frontmatter_json?: SkillFrontmatter;
  readonly run_settings?: SkillRunSettings;
  readonly files?: readonly SkillPackageFile[];
}

/**
 * `versions` and `version_details` are omitted from the generated base before
 * being re-declared. Both were added to `Skill` in the spec and only appeared
 * here when the stale orval client was regenerated in Phase 1c, and both
 * conflict with this slice's local shapes rather than refining them:
 *
 *  - `versions` is generated MUTABLE; a `readonly` array is not assignable to
 *    a mutable one, so narrowing it in an `extends` clause is an error.
 *  - `version_details.id` is generated `string | undefined`, while
 *    `SkillVersion.id` is `string | number | undefined` — the wire carries
 *    numeric ids for some versions, so widening here is deliberate.
 *
 * Omitting first keeps the readonly-by-default convention without weakening
 * it. If the spec later tightens `version_details.id` to a single type, drop
 * it from the Omit and delete this note.
 */
export interface SkillRecord extends Omit<GeneratedSkill, 'versions' | 'version_details'> {
  readonly versions?: readonly SkillVersion[];
  readonly version_details?: SkillVersion;
  readonly unused_frontmatter_keys?: readonly string[];
}

export interface SkillDraft {
  readonly name: string;
  readonly description: string;
  readonly instructions: string;
  readonly tags: readonly string[];
}

export interface SkillListPage {
  readonly items: readonly SkillRecord[];
  readonly total: number;
  readonly page: number;
  readonly pageSize: number;
  readonly totalPages: number;
}

export interface SkillWriteInput {
  readonly name: string;
  readonly description: string;
  readonly instructions: string;
  readonly tags: readonly string[];
  readonly frontmatter_json?: SkillFrontmatter;
  readonly run_settings?: SkillRunSettings;
}

interface SkillPluginImportResponse {
  readonly skills: readonly SkillRecord[];
}

/** One skill of an archive import answered with a choice (`results[]`). */
export interface SkillImportResultEntry {
  readonly skill_id: string;
  readonly name: string;
  readonly outcome: SkillImportOutcome;
  readonly saved_version_name?: string;
}

export type SkillImportOutcome = 'created' | 'replaced' | 'duplicated';

/** What the server adds when the request carried `on_conflict` (contract 1.151). */
interface SkillImportExtras {
  readonly notice?: string;
  readonly outcome?: SkillImportOutcome;
  /** With `replaced`: the named version that holds the old skill. */
  readonly saved_version_name?: string;
  readonly results?: readonly SkillImportResultEntry[];
}

export type SkillImportResponse =
  | (SkillRecord & SkillImportExtras)
  | (SkillPluginImportResponse & SkillImportExtras);

type SkillImportOnConflict = 'ask' | 'replace' | 'duplicate';

/** The import of one file, with what the person chose when the name is taken. */
export interface SkillImportRequest {
  readonly file: File;
  readonly onConflict: SkillImportOnConflict;
  /** Replace: the skill to overwrite, one of the matches the check listed. */
  readonly targetId?: string | undefined;
  /** Replace: the `base_state` of that match, so an edit since the check is caught. */
  readonly expectedBase?: string | undefined;
  /**
   * Replace of a plugin with several skills: the `base_state` of each OTHER
   * skill it overwrites, by skill id, so every one of them is protected against
   * an edit made after the check, not only the `targetId` skill.
   */
  readonly expectedBases?: Readonly<Record<string, string>> | undefined;
}
