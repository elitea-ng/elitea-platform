import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { muiOverrides } from '../mui-overrides';
import { DEFAULT_BRAND_PACK, LEGACY_ROLES } from '../tokens';

/**
 * The component overrides read a role, not the legacy id that the role
 * replaces (ADR-0062 stage 4). Check 10 of the theme gate does not count the
 * brand layer, so this test holds the folder. It also sees a read behind
 * `const { palette } = theme.vars`.
 */
const OVERRIDES = join(import.meta.dirname, '..', 'mui-overrides');
const LEGACY_IDS = Object.values(LEGACY_ROLES).flat();
const LEGACY_READ = new RegExp(`\\bpalette\\.(?:${LEGACY_IDS.map((id) => id.replaceAll('.', '\\.')).join('|')})(?![\\w.])`, 'g');

/** The names that MUI's `Typography` gives to `text.primary` and `text.secondary` in its `color` prop. */
const LEGACY_PROP = /'text(?:Primary|Secondary)'/g;
/**
 * `Typography` takes a palette key or `text<Name>` as `color`; a path to a
 * role writes no CSS. `sx` in the default props is no way out: a call site
 * that gives its own `sx` to the slot replaces it.
 */
const NO_ROLE_FORM: Record<string, string[]> = { 'MuiListItemText.ts': ["'textPrimary'"] };

const legacyReads = (source: string): string[] => {
  // A `//` inside a string (`https://…`) has no space before it.
  const code = source.replace(/\/\*[\s\S]*?\*\/|(?<=^|\s)\/\/.*$/gm, '');
  return [...(code.match(LEGACY_READ) ?? []), ...(code.match(LEGACY_PROP) ?? [])];
};

describe('the component overrides and the legacy ids', () => {
  const files = readdirSync(OVERRIDES).filter((name) => /\.tsx?$/.test(name) && !name.includes('.test.'));

  it.each(files)('%s reads no legacy id that has a role', (name) => {
    expect(legacyReads(readFileSync(join(OVERRIDES, name), 'utf8'))).toEqual(NO_ROLE_FORM[name] ?? []);
  });

  it('sees a direct read and a destructured one, and leaves comments and longer ids alone', () => {
    expect(legacyReads('color: theme.vars.palette.text.secondary,')).toEqual(['palette.text.secondary']);
    expect(legacyReads('color: palette.border.lines,')).toEqual(['palette.border.lines']);
    expect(legacyReads("secondary: { color: 'textPrimary' },")).toEqual(["'textPrimary'"]);
    expect(legacyReads("url: 'https://a.b/c.svg', color: palette.border.lines,")).toEqual(['palette.border.lines']);
    expect(legacyReads('// palette.text.secondary')).toEqual([]);
    expect(legacyReads('/* palette.error.main */ palette.text.primaryish')).toEqual([]);
  });
});

/**
 * Which part reads which role. The source check above passes when a part
 * reads the wrong role, and the two text roles are easy to exchange: the
 * legacy id of `role.textMuted` is `text.primary`. A class is written
 * without its `Mui`, which lint rule R-T6 keeps for `mui-overrides`.
 */
const READS: Record<string, string[]> = {
  text: [
    'MuiBadge | badge | color',
    'MuiButton | secondary | color',
    'MuiButton | iconCounter | color',
    'MuiButton | iconLabel | color',
    'MuiButton | tertiary | &:hover, &:focus-visible | color',
    'MuiButton | elitea secondary | color',
    'MuiButton | elitea tertiary | &:hover, &:focus-visible | color',
    'MuiChip | outlined | color',
    'MuiDialogTitle | root | color',
    'MuiIconButton | secondary | color',
    'MuiIconButton | secondary | & .SvgIcon-root path | fill',
    'MuiIconButton | tertiary | &:hover | color',
    'MuiIconButton | alarm | color',
    'MuiInput | root | & input | color',
    'MuiOutlinedInput | root | color',
    'MuiSelect | select | color',
    'MuiTextField | standard | & input, & textarea | color',
  ],
  textMuted: [
    'MuiAppBar | root | color',
    'MuiButton | iconLabel | &:active | color',
    'MuiButton | tertiary | &:active | color',
    'MuiButton | elitea secondary | &:active | color',
    'MuiButton | elitea tertiary | &:active | color',
    'MuiButton | text | &:active | color',
    'MuiButton | icon | color',
    'MuiChip | outlined | &:where(.Chip-colorDefault:not(.Chip-clickable, .Chip-deletable)) | color',
    'MuiDataGrid | root | & .DataGrid-columnHeaderTitle | color',
    'MuiIconButton | secondary | &:active | color',
    'MuiIconButton | tertiary | &:active | color',
    'MuiIconButton | alarm | &:active | color',
    'MuiTableCell | head | color',
    'MuiTextField | standard | & .FormLabel-root | color',
  ],
  border: [
    'MuiAutocomplete | paper | border',
    'MuiButton | secondary | &:active | border',
    'MuiButton | iconLabel | border',
    'MuiButton | elitea secondary | &:active | border',
    'MuiButton | elitea alarm | &:active | border',
    'MuiButton | text | &:active | border',
    'MuiDataGrid | root | & .DataGrid-columnHeaders | border',
    'MuiDialog | paper | border',
    'MuiDrawer | left | & .Drawer-paper | borderRight',
    'MuiDrawer | right | & .Drawer-paper | borderLeft',
    'MuiIconButton | secondary | &:active | border',
    'MuiIconButton | tertiary | &:active | border',
    'MuiIconButton | alarm | &:active | border',
    'MuiList | border',
    'MuiMenu | paper | border',
    'MuiSelect | standard | &:not(.-error).Input-underline.-disabled:before | borderBottom',
  ],
  primary: [
    'MuiChip | filled primary | background',
  ],
  success: [
    'MuiAlert | filled success | backgroundColor',
    'MuiChip | filled success | background',
  ],
  warning: [
    'MuiAlert | filled warning | backgroundColor',
    'MuiChip | filled warning | background',
  ],
  danger: [
    'MuiButton | outlined error | color',
    'MuiButton | outlined error | borderColor',
    'MuiFormLabel | root | &.-error | color',
    'MuiFormLabel | asterisk | &.-error | color',
    'MuiLink | error | textDecorationColor',
    'MuiTextField | standard | & .FormLabel-root.-error | color',
    'MuiTypography | error | color',
  ],
  dangerFill: [
    'MuiAlert | filled error | backgroundColor',
    'MuiChip | filled error | background',
  ],
  onDangerFill: [
    'MuiAlert | filled error | color',
    'MuiChip | filled error | color',
  ],
};

/** The places in an emitted style that read one of the roles of `READS`, as `[role, place]`. */
function roleReads(node: unknown, place: string[]): [string, string][] {
  if (typeof node === 'string') {
    return [...node.matchAll(/--el-palette-role-(\w+)/g)].flatMap(([, role]) =>
      role !== undefined && role in READS ? [[role, place.join(' | ')] as [string, string]] : [],
    );
  }
  if (typeof node !== 'object' || node === null) return [];
  return Object.entries(node).flatMap(([key, value]) => roleReads(value, [...place, key.replaceAll('.Mui', '.')]));
}

describe('the component overrides and the roles', () => {
  const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
  const emitted = (style: unknown): unknown =>
    typeof style === 'function' ? (style as (arg: unknown) => unknown)({ theme, ownerState: {} }) : style;
  const reads = Object.entries(muiOverrides()).flatMap(([name, entry]) => {
    const { styleOverrides = {}, variants = [] } = entry as {
      styleOverrides?: Record<string, unknown>;
      variants?: { props: Record<string, string>; style: unknown }[];
    };
    return [
      ...Object.entries(styleOverrides).flatMap(([slot, style]) => roleReads(emitted(style), [name, slot])),
      ...variants.flatMap(({ props, style }) => {
        const label = Object.values(props).join(' ');
        return roleReads(emitted(style), label === '' ? [name] : [name, label]);
      }),
    ];
  });

  it.each(Object.entries(READS))('role.%s paints exactly the listed parts', (role, places) => {
    expect(reads.filter(([read]) => read === role).map(([, place]) => place).sort()).toEqual([...places].sort());
  });
});
