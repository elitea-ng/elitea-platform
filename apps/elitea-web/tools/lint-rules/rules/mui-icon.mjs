/**
 * Direct imports of MUI icons, for theme-gate check 10 (the style ratchet)
 * ONLY (ADR-0062 Amendment 4, items 2 and 3). It is not in .oxlintrc.json:
 * existing imports are allowed, a PR may not add more in a folder than it
 * removes (scripts/lib/style-ratchet-core.mjs).
 *
 * A new icon comes from shared/ui/icons (R-I1). The map
 * `src/shared/ui/icons/mui-pairs.json`, `{ "<MUI icon>": { "icon": "<module>",
 * "rotate": <degrees> } }`, names the icon of the set that takes the place of
 * a MUI icon; `rotate` is there for a turned arrow only. The map is read from
 * THIS checkout, next to the rule, so theme-gate counts the base tree with the
 * head's map (decision 3.2).
 *
 * Counts each MUI icon that a file imports or re-exports, by its own path
 * (`@mui/icons-material/Close`) or through the barrel. The count is of imports,
 * not of elements: screens pass an icon as a value (`icon: CloseIcon`). A
 * type-only import or export is not counted. The whole package, `import * as`
 * or `export *` from the barrel, is one finding.
 * What the package has beside icons, the type `SvgIconComponent` and helpers
 * such as `utils/createSvgIcon`, is not counted.
 * Known limits: a second use of an icon that the file already imports, and a
 * dynamic `import()`, are not seen. `import '@mui/icons-material/Close'` with no
 * name puts no icon on the screen and is not counted.
 */
import { readFileSync } from 'node:fs';

const PACKAGE = '@mui/icons-material';
const MAP_URL = new URL('../../../src/shared/ui/icons/mui-pairs.json', import.meta.url);

/**
 * MUI icon → { icon, rotate? }. Read at the first message and once per oxlint
 * process: a run that does not use this rule loads the plugin too, and must not
 * need the file (as `brandDurations` does for tokens.json).
 */
let pairs;
const pairsOf = () => (pairs ??= new Map(Object.entries(JSON.parse(readFileSync(MAP_URL, 'utf8')))));

/** `close-icon` → `CloseIcon`: the one export of the module (icons.smoke.test.tsx holds it). */
const exportName = (moduleName) => moduleName.replace(/(?:^|-)([a-z0-9])/g, (_, first) => first.toUpperCase());

function message(muiIcon) {
  const pair = pairsOf().get(muiIcon);
  if (!pair) {
    return `[mui-icon] ${muiIcon} has no pair in shared/ui/icons: add the icon to shared/ui/icons and its row to mui-pairs.json there`;
  }
  const turned = pair.rotate ? `, turned ${pair.rotate}°` : '';
  return `[mui-icon] ${muiIcon} → ${exportName(pair.icon)} from shared/ui/icons/${pair.icon}${turned}`;
}

/** The name of each icon starts with a capital. */
const isIcon = (name) => /^[A-Z]/.test(name) && name !== 'SvgIconComponent';

const WHOLE_PACKAGE = `[mui-icon] all of ${PACKAGE} at once: take each icon from shared/ui/icons`;

const nameOf = (node) => (node.type === 'Identifier' ? node.name : node.value);

export const muiIcon = {
  meta: {
    type: 'suggestion',
    docs: { description: 'R-I1: a new icon comes from shared/ui/icons; mui-pairs.json names it for a MUI icon' },
    schema: [],
  },
  create(context) {
    /** `names` gives the icons that the statement takes from the barrel, or null for all of them. */
    const check = (node, names) => {
      const source = node.source?.value;
      if (typeof source !== 'string') return;
      if (source === PACKAGE && names === null) context.report({ node, message: WHOLE_PACKAGE });
      const taken = source.startsWith(`${PACKAGE}/`) ? [source.split('/').pop()] : source === PACKAGE ? (names ?? []) : [];
      for (const name of taken.filter(isIcon)) context.report({ node, message: message(name) });
    };
    return {
      ImportDeclaration(node) {
        const specifiers = node.specifiers.filter((spec) => spec.importKind !== 'type');
        if (node.importKind === 'type' || specifiers.length === 0) return;
        // A namespace is all of the package; a default beside named ones does not hide them.
        const named = specifiers.filter((spec) => spec.type === 'ImportSpecifier');
        const all = specifiers.some((spec) => spec.type === 'ImportNamespaceSpecifier') || named.length === 0;
        check(node, all ? null : named.map((spec) => nameOf(spec.imported)));
      },
      ExportNamedDeclaration(node) {
        const specifiers = node.specifiers.filter((spec) => spec.exportKind !== 'type');
        if (node.exportKind === 'type' || specifiers.length === 0) return;
        check(node, specifiers.map((spec) => nameOf(spec.local)));
      },
      ExportAllDeclaration(node) {
        if (node.exportKind !== 'type') check(node, null);
      },
    };
  },
};
