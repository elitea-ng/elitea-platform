/**
 * The colour behind a person's initials in Settings › Profile when they have no
 * picture. The same name always gives the same colour, in both schemes and in
 * every brand, so it is not a theme token (ADR-0062 Amendment 2, item 6).
 *
 * `stringToColor` of `shared/lib/string.ts` is another function: it gives other
 * colours.
 */
export function profileAvatarColor(name: string): string {
  let hash = 0;
  for (let index = 0; index < name.length; index += 1) {
    hash = name.charCodeAt(index) + ((hash << 5) - hash);
  }
  // oxlint-disable-next-line elitea/no-raw-color -- a fixed per-person colour, on the list of legal exceptions of theme-gate check 10.
  return `hsl(${hash % 360}, 50%, 40%)`;
}
