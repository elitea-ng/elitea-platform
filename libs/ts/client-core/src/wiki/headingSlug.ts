/**
 * Heading anchors for a wiki page (issue 3983).
 *
 * ONE COUNTER PER PAGE. The reader renders a page as several runs (text,
 * diagrams, code), so ids assigned per run would repeat; the document model
 * slugs every heading of the page in one pass and the runs read the result.
 *
 * Deterministic: the same markdown gives the same slugs on every parse, so a
 * shared `#slug` link keeps pointing at its heading.
 */

/** A heading label as an anchor: lower case, letters and digits of any script, words joined by `-`. */
export function slugify(label: string): string {
  const slug = label
    .normalize('NFKC')
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, '')
    .trim()
    .replace(/[\s_-]+/g, '-')
    .replace(/^-+|-+$/g, '');
  return slug === '' ? 'section' : slug;
}

/**
 * A slugger for one page: the second "Usage" is `usage-2`, the third
 * `usage-3`. A suffix that is itself taken (a heading literally named
 * "Usage 2") moves on to the next free number.
 */
export function createSlugger(): (label: string) => string {
  const used = new Set<string>();
  return (label) => {
    const base = slugify(label);
    let slug = base;
    for (let n = 2; used.has(slug); n += 1) slug = `${base}-${String(n)}`;
    used.add(slug);
    return slug;
  };
}
