import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor } from 'storybook/test';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import type { SxProps, Theme } from '@mui/material/styles';

import { BRAND_TOKENS } from '@elitea/client-core/brand';

import { COLOR_SCHEME_ATTRIBUTE, resolveBrandPack } from '@/shared/brand';
import { BrandPage, Code, Example, Ink, Muted, roleVariable, Schemes, VariableValue } from '@/test/foundation/Page';

/**
 * The brand colours and the colour roles. The roles come from the brand pack,
 * and each value is read from the page, so a role that the pack gets later
 * shows up here with no change to the story.
 */
const meta = {
  title: 'Foundation/Colours',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

type BrandColour = keyof typeof BRAND_TOKENS.palette;

const BRAND_COLOURS: Readonly<Record<BrandColour, string>> = {
  indigo: 'The one primary action colour in both themes',
  cyan: 'Signal in the dark theme: links, focus, active item. In the light theme it appears only in the logo',
  violet: 'AI only: model badges, AI feature markers',
  orange: 'The dot: one notification or live marker per view',
  ink: 'Dark theme background, light theme text',
  paper: 'Light theme background, text on the primary colour',
};

interface RoleGroup {
  readonly label: string;
  readonly roles: Readonly<Record<string, string>>;
}

const GROUPS: readonly RoleGroup[] = [
  {
    label: 'Surfaces and lines',
    roles: {
      bg: 'Page background',
      surface: 'Panel, block',
      elevated: 'Dialog, menu, raised card',
      border: 'Border',
      borderStrong: 'Strong border, field',
      scrim: 'Backdrop behind a dialog',
    },
  },
  { label: 'Text', roles: { text: 'Main text', textMuted: 'Secondary text', textDisabled: 'Disabled text' } },
  {
    label: 'Actions',
    roles: {
      primary: 'Primary button',
      primaryHover: 'Primary button, hover',
      primaryPressed: 'Primary button, pressed',
      onPrimary: 'Text on the primary button',
      primaryText: 'Primary colour as text or icon',
      signal: 'Link, focus, active item',
      onSignal: 'Text on the signal colour',
      selected: 'Selected row',
      hover: 'Row, hover',
    },
  },
  { label: 'AI and notifications', roles: { ai: 'AI marker', aiText: 'AI text', dot: 'Notification dot' } },
  {
    label: 'Feedback',
    roles: {
      success: 'Success',
      warning: 'Warning',
      danger: 'Error',
      dangerFill: 'Delete button',
      onDangerFill: 'Text on the delete button',
    },
  },
  { label: 'Code', roles: { codeBg: 'Code background', codeText: 'Code text' } },
];

const ROLE_KEY = 'role.';
/** The colour roles of the pack on the page: a served or another brand pack included. */
const packRoles = (): string[] =>
  Object.keys(resolveBrandPack().schemes.light)
    .filter((key) => key.startsWith(ROLE_KEY))
    .map((key) => key.slice(ROLE_KEY.length));

/** The groups, and a last one for the roles of the pack that have no words here yet. */
function allGroups(): readonly RoleGroup[] {
  const described = new Set(GROUPS.flatMap(({ roles }) => Object.keys(roles)));
  const others = packRoles().filter((role) => !described.has(role));
  if (others.length === 0) return GROUPS;
  return [...GROUPS, { label: 'Other', roles: Object.fromEntries(others.map((role) => [role, role])) }];
}

/** A backdrop is seen only on something: half of its swatch is light, half is the primary colour. */
function swatchBackground(role: string): string {
  const colour = `var(${roleVariable(role)})`;
  if (role !== 'scrim') return colour;
  return `linear-gradient(${colour}, ${colour}), linear-gradient(90deg, var(${roleVariable('onPrimary')}) 50%, var(${roleVariable('primary')}) 50%)`;
}

function RoleSwatch({ role, use }: { readonly role: string; readonly use: string }) {
  return (
    <Box data-role={role} sx={roleSx}>
      <Box sx={[swatchSx, { background: swatchBackground(role) }]} />
      <div>
        <Ink variant="bodySmall">{use}</Ink>
        <Muted>
          <Code>{role}</Code> · <VariableValue name={roleVariable(role)} />
        </Muted>
      </div>
    </Box>
  );
}

function BrandColours() {
  return (
    <Box sx={brandSx}>
      {(Object.keys(BRAND_COLOURS) as BrandColour[]).map((id) => {
        const { name, value } = BRAND_TOKENS.palette[id];
        return (
          <div key={id} data-brand-colour={id}>
            <Box sx={[brandSwatchSx, { backgroundColor: value }]} />
            <Ink variant="labelMedium">{name}</Ink>
            <Ink variant="bodySmall">
              <Code>{value}</Code>
            </Ink>
            <Muted>{BRAND_COLOURS[id]}</Muted>
          </div>
        );
      })}
    </Box>
  );
}

export const ColoursPage: Story = {
  name: 'Colours',
  render: () => (
    <BrandPage
      title="Colours"
      lead={
        <>
          Six brand colours, then the roles: which colour each part of the interface takes. Rules, contrast and banned
          pairs are in the{' '}
          <Link href="https://elitea-ng.github.io/elitea-platform/brand/" color="inherit" underline="always">
            brand guide
          </Link>
          .
        </>
      }
    >
      <BrandColours />
      <Schemes>
        {allGroups().map(({ label, roles }) => (
          <Example key={label} label={label}>
            <Box sx={rolesSx}>
              {Object.entries(roles).map(([role, use]) => (
                <RoleSwatch key={role} role={role} use={use} />
              ))}
            </Box>
          </Example>
        ))}
      </Schemes>
    </BrandPage>
  ),
  // Each role of the pack has a swatch with a value in both schemes, and the two halves are in different schemes.
  play: async ({ canvasElement }) => {
    const roles = packRoles();
    const halves = Array.from(canvasElement.querySelectorAll(`[${COLOR_SCHEME_ATTRIBUTE}]`));
    const values = (scheme: string) => {
      // The document has a scheme of its own, so the search starts in the half.
      const inScheme = halves.filter((half) => half.getAttribute(COLOR_SCHEME_ATTRIBUTE) === scheme);
      return roles.map((role) => {
        const [swatch] = inScheme.flatMap((half) => half.querySelector(`[data-role="${role}"] [data-variable]`) ?? []);
        return swatch?.textContent ?? 'no swatch';
      });
    };
    await waitFor(() => expect(values('light')).not.toContain(''));
    for (const scheme of ['light', 'dark']) {
      await expect(values(scheme)).not.toContain('no swatch');
      await expect(values(scheme)).not.toContain('not in the theme');
    }
    const background = roles.indexOf('bg');
    await expect(values('light')[background]).not.toBe(values('dark')[background]);
  },
};

const border: SxProps<Theme> = { border: 1, borderColor: (theme) => theme.vars.palette.role.border };
const brandSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fill, minmax(200px, 1fr))',
  gap: 2,
  mb: 4,
};
const brandSwatchSx = {
  ...border,
  height: 88,
  mb: 1,
  borderRadius: (theme: Theme) => theme.vars.shape.radiusMd,
} as const;
const rolesSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: 'repeat(2, 292px)',
  rowGap: 1.5,
  columnGap: 3,
};
const roleSx: SxProps<Theme> = { display: 'flex', gap: 1.5, alignItems: 'center' };
const swatchSx = {
  ...border,
  width: 56,
  height: 40,
  flex: 'none',
  borderRadius: (theme: Theme) => theme.vars.shape.radiusSm,
} as const;
