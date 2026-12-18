/**
 * The wiki domain's shapes.
 *
 * `RepositoryIdentity` is the one that carries weight: a repository and the
 * branch it was analysed at. The legacy code passed these two around as a
 * string that sometimes carried the branch after a colon and sometimes did
 * not, which is why `parseRepositoryIdentity` exists and why everything
 * downstream takes the parsed pair.
 */

/** A repository and the branch a wiki was generated from. Either may be null. */
export interface RepositoryIdentity {
  repository: string | null;
  branch: string | null;
}

/**
 * Everything the matching rules need about one identity, computed once.
 *
 * `prefix` is the wiki_id form: path components and branch joined by `--`,
 * each part lower-cased with non-alphanumerics collapsed to hyphens. A wiki_id
 * is `owner--repo--branch` for GitHub and can be `org--project--repo--branch`
 * for Azure DevOps, which is why the prefix is built from all path components
 * rather than from an owner/name pair.
 */
export interface RepositoryMatchInfo {
  parsed: RepositoryIdentity;
  prefix: string | null;
  repositoryLeaf: string | null;
  branchPart: string | null;
  leafBranchSuffix: string | null;
  hasBranch: boolean;
}

/**
 * One `pages[]` entry of a version-3 manifest (#3985). Version 2 lists the
 * object keys only; version 3 lists objects that describe each page, with
 * the key under `key` — under `{wiki_id}/versions/{wiki_version_id}/`, so
 * each version reads its own page bodies.
 */
export interface WikiManifestPage {
  key: string;
  /** `index` is the README the engine writes first. */
  kind?: 'index' | 'page';
  title?: string;
  /** The section's folder slug; empty for the README. */
  section?: string;
  section_title?: string;
  order?: number;
  status?: 'ok' | 'failed';
  /** Why the page failed; only on a failed page. */
  error?: string;
  key_files?: string[];
  /**
   * The planner's id of the page, `"{section}#{page}"` (issue 3994 L7): what
   * regenerating one page names. Absent from the README and from wikis
   * generated before it.
   */
  page_id?: string;
  /**
   * Questions the engine wrote for the page from what the planner asked it to
   * cover (issue 3994 L5); "Ask about this page" offers them. Absent on a
   * failed page.
   */
  suggested_questions?: string[];
}

/** A generated wiki's manifest, as the provider writes it. */
export interface WikiManifest {
  schema_version?: number;
  wiki_id?: string;
  wiki_title?: string;
  description?: string;
  wiki_version_id?: string;
  created_at?: string;
  canonical_repo_identifier?: string;
  /** `{canonical_repo_identifier}@{wiki_version_id}` — the engine's key for this version's repository analysis. */
  analysis_key?: string;
  repository?: string;
  branch?: string;
  /**
   * Object keys (`schema_version` 2) or page descriptions (3, issue 3985):
   * `features/wiki-browser`'s `manifestPages` and page tree (`buildWikiTree`) read both.
   */
  pages?: (string | WikiManifestPage)[];
  provider_type?: string;
  /** Version 3: the sections, in reading order. */
  sections?: { section: string; title: string; order: number }[];
  /** The commit the wiki was generated at; what pins a source link to exact lines. */
  commit_hash?: string | null;
  /** The version's planner structure (issue 3994 L7); null when it kept none. */
  plan_key?: string | null;
}

/** One object in an artifact bucket listing. */
export interface WikiObject {
  key: string;
  size_bytes: number;
  media_type?: string;
  etag?: string;
  modified_at?: string;
}

/**
 * A toolkit's stored configuration, as the settings screens produce it.
 *
 * Deliberately an index signature. The legacy readers accept a dozen aliases
 * for the same field — `github_repository`, `toolkit_configuration_github_repository`,
 * `repository`, `repo` — because the shape has accumulated over several
 * settings screens, and a closed interface here would silently drop the alias a
 * given project happens to be stored under.
 */
export type ToolkitSettings = Record<string, unknown>;

/** A toolkit as the platform returns it. */
export interface Toolkit {
  toolkit_config?: ToolkitSettings;
  configuration?: { parameters?: ToolkitSettings };
  settings?: ToolkitSettings;
}

/**
 * What the page tree takes from the engine's structure file, keyed by
 * `section-dir/page-file` (the web reader's `readStructure` builds it; the
 * structure file holds page bodies, so reading it needs a Markdown parser).
 */
export interface StructureTitles {
  readonly sections: ReadonlyMap<string, string>;
  readonly pages: ReadonlyMap<string, { readonly title: string; readonly order: number }>;
}
