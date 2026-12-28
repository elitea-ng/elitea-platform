/**
 * The `kind` option of a style rule that the style ratchet counts (ADR-0062
 * Amendment 2, item 1). scripts/style-ratchet.oxlintrc.json sets it; then each
 * message starts with the kind in brackets (`[raw-color] R-T1: …`), and check
 * 10 reads the kind from there. Without the option the message is the rule's
 * own, so the main lint and theme-gate check 1 do not change.
 */
export const KIND_SCHEMA = [
  { type: 'object', properties: { kind: { type: 'string' } }, additionalProperties: false },
];

/** `[kind] ` when the option is set, else an empty string. */
export function kindTag(context) {
  const kind = context.options?.[0]?.kind;
  return kind ? `[${kind}] ` : '';
}
