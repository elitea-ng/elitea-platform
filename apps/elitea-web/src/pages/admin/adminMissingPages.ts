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
import { adminWorkViews } from './adminWorkViews';

interface MissingPage {
  readonly id: string;
  readonly label: string;
}

export interface MissingPagesOfView {
  readonly id: string;
  readonly label: string;
  readonly pages: readonly MissingPage[];
}

/** The pages of `table` that `open` (the areas the document opens) leaves out, by work view. */
export function missingPagesByView(
  open: readonly AdminConsoleNavArea[],
  table: readonly AdminConsoleNavArea[] = adminConsoleNavAreas(),
): readonly MissingPagesOfView[] {
  const openIds = new Set(open.flatMap((area) => area.items.map((entry) => entry.id)));
  const missing = new Map(
    table
      .flatMap((area) => area.items)
      .filter((entry) => entry.available && !openIds.has(entry.id))
      .map((entry) => [entry.id, entry] as const),
  );
  return adminWorkViews()
    .map((view) => ({
      id: view.id,
      label: view.label,
      pages: view.pages.flatMap((id) => {
        const entry = missing.get(id);
        return entry === undefined ? [] : [{ id: entry.id, label: entry.label }];
      }),
    }))
    .filter((view) => view.pages.length > 0);
}

export function missingPageCount(byView: readonly MissingPagesOfView[]): number {
  return byView.reduce((total, view) => total + view.pages.length, 0);
}
