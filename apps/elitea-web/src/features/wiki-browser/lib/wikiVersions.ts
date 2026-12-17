/**
 * The wiki versions a toolkit can open, as the header's version picker lists
 * them (issue 3984): newest first, the newest labelled "Latest", each read as
 * `Dec 16, 14:02 · 1a2b3c4d` (when it was generated, at which commit).
 *
 * A VERSION IS A MANIFEST. Every run writes `{wiki_id}/wiki_manifest_{wiki_version_id}.json`,
 * so the versions of one wiki share a `wiki_id` and differ by
 * `wiki_version_id`. The id a choice is remembered by is the version id, and
 * the wiki id when a manifest has none (the older fixtures).
 *
 * Until versioned page keys land (issue 3985), every version of a wiki opens
 * the newest page bodies; the picker makes no claim beyond what it lists.
 */
import type { WikiManifest } from '@/entities/wiki';

export interface WikiVersionOption {
  readonly id: string;
  readonly wiki: WikiManifest;
  /** `Dec 16, 14:02 · 1a2b3c4d`; the title when the manifest has no time. */
  readonly label: string;
  readonly latest: boolean;
}

/** The id a version is chosen and remembered by. */
export function versionId(wiki: WikiManifest): string {
  return wiki.wiki_version_id ?? wiki.wiki_id ?? '';
}

function createdMs(wiki: WikiManifest): number {
  const ms = wiki.created_at === undefined ? Number.NaN : Date.parse(wiki.created_at);
  return Number.isNaN(ms) ? Number.NEGATIVE_INFINITY : ms;
}

/** The first eight characters of the commit, or empty. */
export function shortSha(wiki: WikiManifest): string {
  return (wiki.commit_hash ?? '').slice(0, 8);
}

/**
 * Newest first. A manifest with no time sorts after every dated one, in
 * listing order — `Array.prototype.sort` is stable.
 */
function sortVersions(wikis: readonly WikiManifest[]): WikiManifest[] {
  return [...wikis].sort((a, b) => createdMs(b) - createdMs(a));
}

function versionLabel(wiki: WikiManifest, locale: string | undefined, timeZone: string | undefined): string {
  const ms = createdMs(wiki);
  const sha = shortSha(wiki);
  if (!Number.isFinite(ms)) return [wiki.wiki_title ?? wiki.wiki_id ?? '', sha].filter(Boolean).join(' · ');
  const when = new Intl.DateTimeFormat(locale, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
    ...(timeZone === undefined ? {} : { timeZone }),
  }).format(ms);
  return sha === '' ? when : `${when} · ${sha}`;
}

export function versionOptions(
  wikis: readonly WikiManifest[],
  options: { readonly locale?: string; readonly timeZone?: string } = {},
): WikiVersionOption[] {
  return sortVersions(wikis).map((wiki, index) => ({
    id: versionId(wiki),
    wiki,
    label: versionLabel(wiki, options.locale, options.timeZone),
    latest: index === 0,
  }));
}

/**
 * The version to open: the remembered one while the listing still holds it,
 * else the newest. A stored id from before versions were remembered by
 * version id is a wiki id, and still finds its wiki.
 */
export function openVersion(
  wikis: readonly WikiManifest[] | undefined,
  chosen: string | null,
): WikiManifest | undefined {
  if (wikis === undefined) return undefined;
  const sorted = sortVersions(wikis);
  if (chosen !== null) {
    const exact = sorted.find((wiki) => versionId(wiki) === chosen) ?? sorted.find((wiki) => wiki.wiki_id === chosen);
    if (exact !== undefined) return exact;
  }
  return sorted[0];
}
