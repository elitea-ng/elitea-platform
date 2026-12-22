/**
 * The name an export writes for a skill (#4373).
 *
 * A skill's name here is a free display name. An export writes a lowercase
 * `name` the Agent Skills specification accepts, and keeps the real name in
 * `metadata.display_name`. This is the server's rule
 * (`SlugifySkillName` in `internal/api/v2/skills/frontmatter.go`), read the same
 * way so the form can show the result before anything is saved:
 *
 * - a name that is already a spec name (lowercase letters and digits in
 *   segments with single hyphens, at most 64 characters, without the words
 *   `claude` and `anthropic`) is written as it is;
 * - any other name is lowercased, every run of other characters becomes one
 *   hyphen, the two reserved words are cut out, and the result is trimmed and
 *   cut to 64 characters;
 * - a name with no letter A-Z and no digit left has no export name. The server
 *   then writes `skill`, which names no skill in particular.
 *
 * Only the ASCII letters and digits count, as on the server. Where Go and
 * JavaScript lower-case a rare character differently (an uppercase dotted I),
 * the hyphen placement can differ by one; the server's export is the source of
 * truth, and this is what the form tells before it.
 */
const MAX_EXPORT_NAME_LENGTH = 64;
const RESERVED_WORDS = ['claude', 'anthropic'] as const;
const SPEC_NAME = /^[a-z0-9]+(-[a-z0-9]+)*$/;

function codePointLength(text: string): number {
  return Array.from(text).length;
}

function isSpecName(name: string): boolean {
  return name !== '' && codePointLength(name) <= MAX_EXPORT_NAME_LENGTH && SPEC_NAME.test(name) && !RESERVED_WORDS.some((word) => name.includes(word));
}

/** The export name of `name`, or `undefined` when none can be made from it. */
export function skillExportName(name: string): string | undefined {
  if (isSpecName(name)) return name;
  let slug = `${name}.md`.toLowerCase().replace(/\.md$/i, '').replace(/[^a-z0-9]+/g, '-');
  for (const word of RESERVED_WORDS) slug = slug.split(word).join('-');
  slug = slug.replace(/-+/g, '-').replace(/^-+|-+$/g, '');
  slug = Array.from(slug).slice(0, MAX_EXPORT_NAME_LENGTH).join('').replace(/-+$/, '');
  return slug === '' ? undefined : slug;
}

/**
 * Whether no export name can be made from `name`, so the form refuses it. A
 * skill that already holds this name (`savedName`) is never refused for it:
 * saving its other fields must keep working.
 */
export function isSkillNameRefused(name: string, savedName?: string): boolean {
  const trimmed = name.trim();
  if (trimmed === '' || trimmed === savedName?.trim()) return false;
  return skillExportName(trimmed) === undefined;
}
