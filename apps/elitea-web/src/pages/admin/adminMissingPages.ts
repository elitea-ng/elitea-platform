/**
 * The pages a caller's roles do not open (issue 4616): the numbers behind the
 * "Some pages need another role" line of Home.
 *
 * "Missing" is a KNOWN closed page: the table knows the page, this build has
 * it, and the capability document does not open it. A page the build cannot
 * show (`available: false`) is not missing, and an unknown document never gets
 * here (Home is not drawn without one). The names come from the table of
 * `./adminConsoleAreas`, so a new page is listed here with no change.
 */
import { adminConsoleNavAreas, type AdminConsoleNavArea } from './adminConsoleAreas';

interface MissingPage {
  readonly id: string;
  readonly label: string;
}

export interface MissingPagesOfArea {
  readonly id: string;
  readonly label: string;
  readonly pages: readonly MissingPage[];
}

/** The pages of `table` that `open` (the areas the document opens) leaves out, by area. */
export function missingPagesByArea(
  open: readonly AdminConsoleNavArea[],
  table: readonly AdminConsoleNavArea[] = adminConsoleNavAreas(),
): readonly MissingPagesOfArea[] {
  const openIds = new Set(open.flatMap((area) => area.items.map((entry) => entry.id)));
  return table
    .map((area) => ({
      id: area.id,
      label: area.label,
      pages: area.items
        .filter((entry) => entry.available && !openIds.has(entry.id))
        .map((entry) => ({ id: entry.id, label: entry.label })),
    }))
    .filter((area) => area.pages.length > 0);
}

export function missingPageCount(byArea: readonly MissingPagesOfArea[]): number {
  return byArea.reduce((total, area) => total + area.pages.length, 0);
}
