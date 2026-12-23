/**
 * The roles that are read as text, an icon or an edge, with the surfaces and
 * the minimum contrast the brand guide promises for them (ADR-0062 Amendment 3).
 *
 * This is a copy of the contract pairs of `tokens.json`. The file itself is not
 * imported: it would put the whole guide, with the product name, into the
 * bundle, and a client-branded build refuses that.
 * `__tests__/readableFloor.test.ts` fails when the two differ.
 *
 * Not here: a role that is only a fill or a label on a fill (`onPrimary`,
 * `onSignal`), the neutrals, and the non-text `ai`.
 */
export interface ContrastFloor {
  readonly role: string;
  /** The surface roles the role is held against, without the group. */
  readonly surfaces: readonly string[];
  readonly min: number;
}

/** The same pairs hold in both schemes. */
export const CONTRAST_FLOORS: readonly ContrastFloor[] = [
  { role: 'signal', surfaces: ['bg', 'surface', 'elevated'], min: 4.5 },
  { role: 'aiText', surfaces: ['bg', 'elevated'], min: 4.5 },
  { role: 'success', surfaces: ['bg', 'surface'], min: 4.5 },
  { role: 'warning', surfaces: ['bg', 'surface'], min: 4.5 },
  { role: 'danger', surfaces: ['bg', 'surface', 'elevated'], min: 4.5 },
  { role: 'borderStrong', surfaces: ['bg', 'surface', 'elevated'], min: 3 },
];
