import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect } from 'storybook/test';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import { useTheme, type SxProps, type Theme } from '@mui/material/styles';

import type { EliteaTypographyVariant } from '@/shared/brand/typeScale';
import { BrandPage, Code, Example, Muted, Schemes } from '@/test/foundation/Page';

/**
 * The font families and the text styles. Each family, size, weight and line
 * height is read from the built theme.
 */
const meta = {
  title: 'Foundation/Typography',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

const FAMILIES = [
  { key: 'fontFamilyDisplay', use: 'Headings and logo', weight: 700 },
  { key: 'fontFamily', use: 'Interface and text', weight: 400 },
  { key: 'fontFamilyMono', use: 'Code, URLs, IDs', weight: 400 },
] as const;

const STYLES: Readonly<Record<EliteaTypographyVariant, string>> = {
  headingLarge: 'Page title',
  headingMedium: 'Dialog or section title',
  headingSmall: 'Block title',
  labelStrong: 'Strong label',
  labelMedium: 'Label, menu item',
  bodyMedium: 'Main text',
  labelSmall: 'Button, small label',
  bodySmall: 'Hint, date',
  subtitle: 'Overline',
};

const ALPHABET = ['ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz', '0123456789 — . , : ; ! ? @ # %'];

/** The first family of a CSS font stack: the one the brand names. */
const firstFamily = (stack: string | undefined): string => ((stack ?? '').split(',')[0] ?? '').replace(/["']/g, '');

/** A size of the theme in px. The theme writes sizes in rem. */
const inPx = (size: unknown): number => Number.parseFloat(String(size)) * 16;

function Families() {
  const { typography } = useTheme();
  return (
    <Box sx={familiesSx}>
      {FAMILIES.map(({ key, use, weight }) => (
        <div key={key} data-family={firstFamily(typography[key])}>
          <Typography
            variant="headingLarge"
            component="h2"
            sx={[inkSx, { fontFamily: typography[key], fontWeight: weight }]}
          >
            {firstFamily(typography[key])}
          </Typography>
          <Muted>{use}</Muted>
          <Box sx={{ mt: 1.5 }}>
            {ALPHABET.map((line) => (
              <Typography
                key={line}
                variant="headingSmall"
                component="div"
                sx={[inkSx, { fontFamily: typography[key], fontWeight: weight }]}
              >
                {line}
              </Typography>
            ))}
          </Box>
        </div>
      ))}
    </Box>
  );
}

function StyleRow({ variant }: { readonly variant: EliteaTypographyVariant }) {
  const { typography } = useTheme();
  const style = typography[variant];
  const { fontFamily, fontWeight, lineHeight, letterSpacing } = style;
  const tracking = letterSpacing === undefined || letterSpacing === 'normal' ? '' : ` · tracking ${letterSpacing}`;
  return (
    <Box sx={{ display: 'contents' }}>
      <Muted>
        <Code>{variant}</Code>
        <br />
        {firstFamily(fontFamily ?? typography.fontFamily)} · <span data-size>{inPx(style.fontSize)}</span> px ·{' '}
        {fontWeight}
        <br />
        line height {lineHeight}
        {tracking}
      </Muted>
      <div data-style={variant}>
        {[STYLES[variant], 'Choose the toolkit type'].map((sample) => (
          <Typography key={sample} variant={variant} component="div" sx={inkSx}>
            {sample}
          </Typography>
        ))}
      </div>
    </Box>
  );
}

export const TypographyPage: Story = {
  name: 'Typography',
  render: () => (
    <BrandPage
      title="Typography"
      lead="Three families and the nine text styles of the web app. The font files have no Cyrillic: Cyrillic text is drawn in the system font."
    >
      <Families />
      <Schemes>
        <Example label="Text styles">
          <Box sx={stylesSx}>
            {(Object.keys(STYLES) as EliteaTypographyVariant[]).map((variant) => (
              <StyleRow key={variant} variant={variant} />
            ))}
          </Box>
        </Example>
        {/* The accessibility check of the page reads it in both schemes: the red of a fill fails on the dark one. */}
        <Example label="Error message">
          <Typography variant="bodyMedium" color="error">
            The change was not saved. Try again.
          </Typography>
        </Example>
      </Schemes>
    </BrandPage>
  ),
  // The files of the three families load, so no sample is in a fallback font; a sample has the size its row names.
  play: async ({ canvasElement }) => {
    const families = Array.from(
      canvasElement.querySelectorAll<HTMLElement>('[data-family]'),
      (el) => el.dataset['family'],
    );
    await expect(families).toHaveLength(3);
    for (const family of families) {
      const faces = await document.fonts.load(`16px "${family}"`);
      await expect(
        faces.map((face) => face.status),
        `faces of ${family}`,
      ).toEqual(['loaded']);
    }
    const samples = Array.from(canvasElement.querySelectorAll('[data-style]'));
    await expect(samples).toHaveLength(2 * Object.keys(STYLES).length);
    for (const sample of samples) {
      const named = sample.previousElementSibling?.querySelector('[data-size]')?.textContent;
      const [text] = Array.from(sample.children);
      if (text === undefined) throw new Error('a text style has no sample');
      // A size of the theme is rounded to four places of rem, so a fractional px size is compared as a number.
      await expect(Number.parseFloat(getComputedStyle(text).fontSize)).toBeCloseTo(Number(named), 2);
    }
  },
};

const inkSx = { color: (theme: Theme) => theme.vars.palette.role.text } as const;
const familiesSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fit, minmax(320px, 1fr))',
  gap: 4,
  mb: 4,
};
const stylesSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: '210px 330px',
  rowGap: 2,
  columnGap: 2,
  alignItems: 'center',
};
