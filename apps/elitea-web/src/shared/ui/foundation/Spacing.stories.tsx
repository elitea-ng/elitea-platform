import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect } from 'storybook/test';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { BRAND_TOKENS } from '@elitea/client-core/brand';

import { CSS_VAR_PREFIX, resolveBrandPack } from '@/shared/brand';
import { BrandPage, Code, Example, Ink, Muted, roleVariable, Schemes, VariableValue } from '@/test/foundation/Page';

/**
 * The spacing steps, the radii, the layers with their shadow, and the focus
 * outline. The unit and the radii are those of the brand pack on the page.
 */
const meta = {
  title: 'Foundation/Spacing, radius, shadow',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

/** The spacing unit of `buildTheme.ts` in px, for each density of a pack. */
const UNIT_PX = { comfortable: 8, compact: 6 } as const;

/** The steps of the brand scale as code writes them: a number of units. */
const STEPS = BRAND_TOKENS.space.steps.filter((px) => px > 0).map((px) => px / UNIT_PX.comfortable);

const RADII = [
  ['radiusSm', 'Small'],
  ['radiusMd', 'Medium'],
  ['radiusLg', 'Large'],
  ['radiusPill', 'Full'],
] as const;

const LAYERS = [
  ['bg', 'Page'],
  ['surface', 'Panel'],
  ['elevated', 'Over the page'],
] as const;

const SHADOW = `--${CSS_VAR_PREFIX}-palette-boxShadow-default`;

function Spacing({ unit }: { readonly unit: number }) {
  return (
    <Box sx={spacingSx}>
      <Muted>Size</Muted>
      <Muted>In code</Muted>
      <span />
      {STEPS.map((step) => (
        <Box key={step} data-step={step} sx={{ display: 'contents' }}>
          <Ink>{step * unit} px</Ink>
          <Muted>
            <Code>{step}</Code>
          </Muted>
          <Box sx={[barSx, { width: (theme) => theme.spacing(step) }]} />
        </Box>
      ))}
    </Box>
  );
}

function Radii() {
  const { shape } = resolveBrandPack();
  return (
    <Box sx={rowSx}>
      {RADII.map(([key, name]) => (
        <div key={key} data-radius={key}>
          <Box sx={[radiusSx, { borderRadius: (theme) => theme.vars.shape[key] }]} />
          <Ink>
            {name}
            {key === 'radiusPill' ? '' : ` · ${shape[key]} px`}
          </Ink>
          <Muted>
            <Code>{key}</Code>
          </Muted>
        </div>
      ))}
    </Box>
  );
}

function Layers() {
  return (
    <>
      <Box sx={[rowSx, { p: 1, pb: 2 }]}>
        {LAYERS.map(([role, name]) => (
          <Box
            key={role}
            sx={[layerSx, { backgroundColor: `var(${roleVariable(role)})` }, role === 'elevated' && raisedSx]}
          >
            <Ink>{name}</Ink>
            <Muted>
              <Code>{role}</Code>
            </Muted>
          </Box>
        ))}
      </Box>
      <Box sx={{ maxWidth: 560 }}>
        <Muted>
          Shadow: <VariableValue name={SHADOW} />
        </Muted>
      </Box>
    </>
  );
}

function KeyboardFocus() {
  const { width, offset, color } = BRAND_TOKENS.focus;
  return (
    <Box sx={[rowSx, { p: 1, alignItems: 'center' }]}>
      <Box sx={[focusSx, { outline: `${width} solid var(${roleVariable(color)})`, outlineOffset: offset }]} />
      <Ink>
        Outline {Number.parseFloat(width)} px, gap {Number.parseFloat(offset)} px, colour <Code>{color}</Code>
      </Ink>
    </Box>
  );
}

function SpacingRadiusShadow() {
  const unit = UNIT_PX[resolveBrandPack().shape.density];
  return (
    <BrandPage
      title="Spacing, radius, shadow"
      lead={`The grid step is ${unit} px. In code, spacing is a number of steps: 2 is ${2 * unit} px. Half steps are allowed.`}
    >
      <Schemes>
        <Example label="Spacing">
          <Spacing unit={unit} />
        </Example>
        <Example label="Radius">
          <Radii />
        </Example>
        <Example label="Layers and shadow">
          <Layers />
        </Example>
        <Example label="Keyboard focus">
          <KeyboardFocus />
        </Example>
      </Schemes>
    </BrandPage>
  );
}

export const SpacingRadiusShadowPage: Story = {
  name: 'Spacing, radius, shadow',
  render: () => <SpacingRadiusShadow />,
  // Each bar is as wide, and each corner as round, as the text next to it says.
  play: async ({ canvasElement }) => {
    const steps = Array.from(canvasElement.querySelectorAll('[data-step]'));
    await expect(steps).toHaveLength(2 * STEPS.length);
    for (const step of steps) {
      const bar = step.lastElementChild;
      if (bar === null) throw new Error('a step has no bar');
      await expect(`${bar.getBoundingClientRect().width} px`).toBe(step.firstElementChild?.textContent);
    }
    for (const [key, name] of RADII.filter(([key]) => key !== 'radiusPill')) {
      const corner = canvasElement.querySelector(`[data-radius="${key}"] > div`);
      if (corner === null) throw new Error(`no sample of ${key}`);
      const radius = Number.parseFloat(getComputedStyle(corner).borderRadius);
      await expect(corner.nextElementSibling?.textContent).toBe(`${name} · ${radius} px`);
    }
  },
};

const outline: SxProps<Theme> = { border: 1, borderColor: (theme) => theme.vars.palette.role.borderStrong };
const surface = { backgroundColor: (theme: Theme) => theme.vars.palette.role.surface } as const;
const spacingSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: '64px 64px max-content',
  rowGap: 1,
  columnGap: 2,
  alignItems: 'center',
  minWidth: 560,
};
const barSx = { height: 16, backgroundColor: (theme: Theme) => theme.vars.palette.role.primary } as const;
const rowSx = { display: 'flex', gap: 3 } as const;
const radiusSx = { ...outline, ...surface, width: 112, height: 72, mb: 1 } as const;
const layerSx = {
  width: 160,
  height: 88,
  p: 1.5,
  border: 1,
  borderColor: (theme: Theme) => theme.vars.palette.role.border,
  borderRadius: (theme: Theme) => theme.vars.shape.radiusMd,
} as const;
const raisedSx = { boxShadow: `var(${SHADOW})` } as const;
const focusSx = {
  ...surface,
  width: 160,
  height: 40,
  borderRadius: (theme: Theme) => theme.vars.shape.radiusSm,
} as const;
