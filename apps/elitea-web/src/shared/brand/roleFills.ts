import { readableOn } from './contrast';
import type { SchemeRecord } from './schema';
import { DEFAULT_BRAND_PACK, ROLE_GROUP } from './tokens';

/** WCAG AA for normal text: what a label on a fill must read. */
const LABEL_MIN = 4.5;

/**
 * The fills that a component paints from a role and whose label comes from an
 * id of the legacy layer: the legacy `main` (what MUI derives `contrastText`
 * from) and the label id that goes with it. `role` is the fill role, without
 * the group. `labelRole` is the label role of the fill, when it has one.
 */
const FILLS = [
  { role: 'primary', main: 'primary.main' },
  { role: 'success', main: 'success.main', label: 'success.contrastText' },
  { role: 'warning', main: 'warning.main' },
  { role: 'dangerFill', main: 'error.main', label: 'error.contrastText', labelRole: 'onDangerFill' },
] as const;

/**
 * A chip or an alert paints its fill from the role and its label from the
 * legacy layer. A pack that states only the role would leave the legacy `main`
 * (and so the label MUI derives from it, or the label the pack states for the
 * default fill) at the old colour, and the label could not be read on the
 * colour that is painted. So, for a fill role the pack states and tunes:
 *
 *  - the legacy `main` follows the role when the pack does not state it (a
 *    pack that states both keeps both as stated);
 *  - a label the pack does not state is the first of the old label, white and
 *    the dark ink of the reference pack that reads 4.5:1 on the fill, else
 *    the best of them. `primary` and `warning` have no label id: MUI reads
 *    their `contrastText` from the `main` that has just followed the role.
 *
 * A pack that states no role, or states it at its default, is not touched: the
 * default pack and a pack with only a hue resolve as before.
 */
export function followRoleFills(
  resolved: Record<string, string>,
  record: SchemeRecord,
  tunes: (id: string) => boolean,
): void {
  const reference = DEFAULT_BRAND_PACK.schemes;
  const white = reference.light[`${ROLE_GROUP}.onPrimary`] as string;
  const ink = reference.light[`${ROLE_GROUP}.text`] as string;
  for (const fill of FILLS) {
    const fillId = `${ROLE_GROUP}.${fill.role}`;
    if (record[fillId] === undefined || !tunes(fillId) || record[fill.main] !== undefined) continue;
    const painted = resolved[fillId] as string;
    resolved[fill.main] = painted;
    if (!('label' in fill)) continue;
    const labelRoleId = 'labelRole' in fill ? `${ROLE_GROUP}.${fill.labelRole}` : undefined;
    const statesLabel = record[fill.label] !== undefined || (labelRoleId !== undefined && tunes(labelRoleId));
    if (statesLabel) continue;
    const label = readableOn(painted, [resolved[fill.label] as string, white, ink], LABEL_MIN);
    resolved[fill.label] = label;
    if (labelRoleId !== undefined) resolved[labelRoleId] = label;
  }
}
