import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import FormControlLabel from '@mui/material/FormControlLabel';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import { BaseCheckbox } from '../BaseCheckbox';
import { Card, type CardProps } from '.';

const content = (
  <>
    <Typography component="h3" variant="headingSmall">
      Code reviewer
    </Typography>
    <Typography variant="bodyMedium">Reviews code changes and reports findings.</Typography>
  </>
);

const openContent = (
  <>
    <Typography component="h3" variant="headingSmall">
      <Link href="#code-reviewer" color="inherit" underline="hover" data-card-open>
        Code reviewer
      </Link>
    </Typography>
    <Typography variant="bodyMedium">Reviews code changes and reports findings.</Typography>
  </>
);

function tokenColor(card: HTMLElement, token: string): string {
  const probe = card.ownerDocument.createElement('span');
  probe.style.color = `var(--el-palette-${token})`;
  card.append(probe);
  const color = getComputedStyle(probe).color;
  probe.remove();
  return color;
}

/** The card's own style rules (not inside a media query), from the live stylesheets. */
function cardRules(card: HTMLElement): CSSStyleRule[] {
  const classes = Array.from(card.classList).map((name) => `.${name}`);
  return Array.from(card.ownerDocument.styleSheets)
    .flatMap((sheet) => Array.from(sheet.cssRules))
    .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule)
    .filter((rule) => classes.some((name) => rule.selectorText.startsWith(name)));
}

/** Chromium checks lengths and colours that jsdom cannot resolve from CSS variable shorthands. */
async function checkSurface(card: HTMLElement, props: CardProps) {
  const style = getComputedStyle(card);
  await expect(style.backgroundColor).toBe(tokenColor(card, 'background-card-default'));
  await expect(style.borderTopColor).toBe(tokenColor(card, 'role-border'));
  await expect(style.borderTopWidth).toBe('1px');
  await expect(style.borderTopStyle).toBe('solid');
  await expect(style.borderRadius).toBe('14px');
  for (const side of ['paddingTop', 'paddingRight', 'paddingBottom', 'paddingLeft'] as const) {
    await expect(style[side]).toBe(`${(props.padding ?? 2) * 8}px`);
  }
  await expect(style.gap).toBe(`${(props.gap ?? 1.5) * 8}px`);
  if (props.interactive && props.selected) {
    await expect(style.outlineColor).toBe(tokenColor(card, 'role-borderStrong'));
    await expect(style.outlineWidth).toBe('2px');
    await expect(style.outlineOffset).toBe('-2px');
  }
  if (props.interactive && props.disabled) {
    await expect(style.opacity).toBe('0.5');
    await expect(style.cursor).toBe('default');
  }
}

const meta = {
  title: 'shared/ui/Card',
  component: Card,
  parameters: { a11y: { test: 'error' } },
  args: { size: { width: '18.75rem' }, children: content, 'data-testid': 'card' },
  play: async ({ canvasElement, args }) => {
    await checkSurface(within(canvasElement).getByTestId('card'), args);
  },
} satisfies Meta<typeof Card>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Static: Story = {};

export const Interactive: Story = {
  args: { interactive: true, focusTarget: '[data-card-open]', children: openContent },
};

export const KeyboardFocus: Story = {
  args: { interactive: true, focusTarget: '[data-card-open]', children: openContent },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await checkSurface(canvas.getByTestId('card'), args);
    // Tab, not .focus(): only keyboard focus is :focus-visible after a pointer click on the page.
    await userEvent.tab();
    const link = canvas.getByRole('link', { name: 'Code reviewer' });
    await expect(link).toHaveFocus();
    const card = canvas.getByTestId('card');
    await expect(getComputedStyle(card).outlineColor).toBe(tokenColor(card, 'focus-ring'));
    await expect(getComputedStyle(card).outlineWidth).toBe('2px');
    await expect(getComputedStyle(card).outlineOffset).toBe('2px');
    await expect(getComputedStyle(link).outlineStyle).toBe('none');
  },
};

export const Hover: Story = {
  args: { interactive: true, focusTarget: '[data-card-open]', children: openContent },
  play: async ({ canvasElement, args }) => {
    const card = within(canvasElement).getByTestId('card');
    await checkSurface(card, args);
    await userEvent.hover(card);
    // A synthetic hover does not set CSS :hover, so read the card's own :hover rule from the live stylesheet.
    const hover = cardRules(card).find((rule) => rule.selectorText.endsWith(':hover'));
    await expect(hover?.style.getPropertyValue('border-color')).toBe('var(--el-palette-role-borderStrong)');
    await expect(hover?.style.getPropertyValue('box-shadow')).toBe('var(--el-palette-background-card-hoverShadow)');
    await expect(hover?.style.getPropertyValue('transform')).toBe('translateY(-1px)');
  },
};

export const Selected: Story = {
  args: {
    interactive: true,
    selected: true,
    children: (
      <>
        {content}
        <FormControlLabel control={<BaseCheckbox defaultChecked />} label="Select Code reviewer" />
      </>
    ),
  },
};

export const Disabled: Story = {
  args: {
    interactive: true,
    disabled: true,
    // As in PublicSkillsCatalog: the dimmed content is inside the disabled control, which carries the state.
    children: (
      <Box
        component="button"
        type="button"
        disabled
        sx={{ all: 'unset', display: 'flex', flexDirection: 'column', gap: 1.5 }}
      >
        <Typography variant="headingSmall" component="span">
          Code reviewer
        </Typography>
        <Typography variant="bodyMedium">Reviews code changes and reports findings.</Typography>
      </Box>
    ),
  },
};

export const PaddingZero: Story = {
  args: {
    interactive: true,
    padding: 0,
    gap: 0,
    focusTarget: '[data-card-open]',
    children: (
      <Box
        component={Link}
        href="#code-reviewer"
        color="inherit"
        underline="none"
        data-card-open
        sx={{ p: 2, display: 'flex', flexDirection: 'column', gap: 1.5 }}
      >
        {content}
      </Box>
    ),
  },
};

export const PaddingDense: Story = { args: { padding: 1.5 } };
export const PaddingDefault: Story = { args: { padding: 2 } };

export const FixedHeightWithFooter: Story = {
  args: {
    size: { width: '18.75rem', height: '14.25rem' },
    children: (
      <>
        {content}
        <Box sx={{ mt: 'auto' }}>
          <Button>Configure</Button>
        </Box>
      </>
    ),
  },
};

export const LongTitle: Story = {
  args: {
    children: (
      <>
        <Typography
          component="h3"
          variant="headingSmall"
          sx={{
            display: '-webkit-box',
            WebkitLineClamp: 2,
            WebkitBoxOrient: 'vertical',
            overflow: 'hidden',
            overflowWrap: 'anywhere',
          }}
        >
          Code reviewer for repositories with a very long project name and several linked teams
        </Typography>
        <Typography variant="bodyMedium">Reviews code changes and reports findings.</Typography>
      </>
    ),
  },
};

export const Grid: Story = {
  play: async ({ canvasElement }) => {
    const cards = within(canvasElement).getAllByRole('article');
    await expect(cards).toHaveLength(3);
    for (const card of cards) await checkSurface(card, { children: null });
  },
  render: () => (
    <Box sx={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(16rem, 1fr))', gap: 2, width: '100%' }}>
      {['Code reviewer', 'Release assistant', 'Documentation editor'].map((title) => (
        <Card key={title} component="article" size={{ height: '12rem' }}>
          <Typography component="h3" variant="headingSmall">
            {title}
          </Typography>
          <Typography variant="bodyMedium">Reviews project content and reports findings.</Typography>
          <Box sx={{ mt: 'auto' }}>
            <Button>Configure {title}</Button>
          </Box>
        </Card>
      ))}
    </Box>
  ),
};
