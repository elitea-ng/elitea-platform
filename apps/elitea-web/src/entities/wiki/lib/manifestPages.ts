/**
 * A manifest's pages, the same shape whichever schema wrote it (#3985).
 *
 * VERSION 3 describes each page: its key under
 * `{wiki_id}/versions/{wiki_version_id}/wiki_pages/…` (each version keeps its
 * own bodies), its title, section, reading order and whether it failed.
 * VERSION 2 lists object keys only, and they are the unversioned
 * `{wiki_id}/wiki_pages/…` objects every older generation overwrote; the
 * title is then the file name, which is what the reader showed before.
 * (Sections and order are for the page tree, which reads them from the v3
 * entries when it lands.) An entry this reader cannot use (no key) is dropped rather
 * than shown as a page that cannot load.
 */
import type { WikiManifest, WikiManifestPage } from '../model/types';

/** One page of a wiki version, whichever schema listed it. */
interface WikiPageEntry {
  /** The manifest's own entry for the page: the key to read and save. */
  readonly key: string;
  readonly title: string;
  readonly failed: boolean;
  readonly error: string | undefined;
}

/** The label a version-2 key is shown under: its file name without `.md`. */
function fileLabel(key: string): string {
  const last = key.split('/').pop() ?? key;
  return last.replace(/\.md$/i, '');
}

function fromKey(key: string): WikiPageEntry {
  return { key, title: fileLabel(key), failed: false, error: undefined };
}

function fromDescription(page: WikiManifestPage): WikiPageEntry {
  return {
    key: page.key,
    title: page.title !== undefined && page.title !== '' ? page.title : fileLabel(page.key),
    failed: page.status === 'failed',
    error: page.error,
  };
}

/** The pages of `manifest`, in the manifest's order. */
export function manifestPages(manifest: WikiManifest): WikiPageEntry[] {
  const entries: WikiPageEntry[] = [];
  for (const page of manifest.pages ?? []) {
    if (typeof page === 'string') {
      if (page !== '') entries.push(fromKey(page));
    } else if (typeof page.key === 'string' && page.key !== '') {
      entries.push(fromDescription(page));
    }
  }
  return entries;
}

/**
 * The pages of `manifest` a question can be grounded in: every page but a
 * failed one, whose object is empty. Attaching it would send an empty context
 * block and an answer that looks grounded in a page it never saw.
 */
export function attachablePages(manifest: WikiManifest | undefined): { id: string; title: string }[] {
  if (manifest === undefined) return [];
  return manifestPages(manifest)
    .filter((page) => !page.failed)
    .map((page) => ({ id: page.key, title: page.title }));
}
