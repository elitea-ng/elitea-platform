import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import TextField from '@mui/material/TextField';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { BaseCheckbox } from '../BaseCheckbox';
import { FormFields, FormFieldset, FormSection } from '.';

function tokenColor(element: HTMLElement, token: string): string {
  const probe = element.ownerDocument.createElement('span');
  probe.style.color = `var(--el-palette-${token})`;
  element.append(probe);
  const color = getComputedStyle(probe).color;
  probe.remove();
  return color;
}

/** The number of columns the browser made of a grid. */
function columns(grid: HTMLElement): number {
  return getComputedStyle(grid).gridTemplateColumns.split(' ').length;
}

interface DemoProps {
  readonly description?: string;
  readonly headingLevel?: 2 | 3 | 4;
  /** The width the area that holds the section gives it. */
  readonly width?: string;
  readonly group?: boolean;
}

/** A settings form section in a frame of a given width, as a page or a tab would give it room. */
function Demo({ description, headingLevel = 2, width = '60rem', group = false }: DemoProps) {
  return (
    <Box
      data-testid="frame"
      sx={{ width }}
    >
      <FormSection
        title="Memory settings"
        description={description}
        headingLevel={headingLevel}
        data-testid="section"
      >
        <FormControlLabel
          control={<BaseCheckbox defaultChecked />}
          label="Remember across conversations"
        />
        <FormFields data-testid="fields">
          <TextField
            size="small"
            label="New memories"
            defaultValue="Always for review"
          />
          <TextField
            size="small"
            label="Memories recalled per turn"
            defaultValue="10"
            helperText="From 1 to 50."
          />
          <TextField
            size="small"
            label="Recall budget (tokens)"
            defaultValue="2000"
            helperText="From 100 to 8000."
          />
        </FormFields>
        {group ? (
          <FormFieldset
            legend="Quiet hours"
            data-testid="group"
          >
            <FormFields>
              <TextField
                size="small"
                type="time"
                label="From"
                defaultValue="22:00"
                slotProps={{ inputLabel: { shrink: true } }}
              />
              <TextField
                size="small"
                type="time"
                label="To"
                defaultValue="07:00"
                slotProps={{ inputLabel: { shrink: true } }}
              />
            </FormFields>
          </FormFieldset>
        ) : null}
      </FormSection>
    </Box>
  );
}

const meta = {
  title: 'shared/ui/FormSection',
  component: Demo,
  parameters: { a11y: { test: 'error' } },
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Heading, explanation, a field on its own line, then fields side by side. */
export const Default: Story = {
  args: { description: 'Saved with the version. Without settings the agent has no memory.' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const section = canvas.getByRole('region', { name: 'Memory settings' });
    const heading = canvas.getByRole('heading', { name: 'Memory settings', level: 2 });
    const description = canvas.getByText(/Saved with the version/);
    const style = getComputedStyle(section);
    await expect(section).toHaveAttribute('aria-labelledby', heading.id);
    await expect(style.rowGap).toBe('12px');
    await expect(style.maxWidth).toBe('768px');
    // No outer margin: the page or tab that stacks sections spaces them.
    await expect(style.marginBottom).toBe('0px');
    // The frame is wider than 48rem: the section stops at its own width.
    await expect(section.getBoundingClientRect().width).toBe(768);
    await expect(getComputedStyle(description).color).toBe(tokenColor(description, 'role-textMuted'));
    // 768px fits three columns of 14rem with 16px between them.
    const fields = canvas.getByTestId('fields');
    await expect(columns(fields)).toBe(3);
    await expect(getComputedStyle(fields).columnGap).toBe('16px');
  },
};

/** No explanation: the fields follow the heading, with no empty line between. */
export const WithoutDescription: Story = {
  play: async ({ canvasElement }) => {
    const section = within(canvasElement).getByTestId('section');
    // Heading, then straight the checkbox's label: no description element between them.
    await expect(section.children[1]?.tagName).toBe('LABEL');
    await expect(section.children).toHaveLength(3);
  },
};

/** A narrow area: the fields wrap to one column. */
export const Narrow: Story = {
  args: { description: 'Saved with the version.', width: '20rem' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(columns(canvas.getByTestId('fields'))).toBe(1);
    await expect(canvas.getByTestId('section').getBoundingClientRect().width).toBe(320);
  },
};

/** Fields under one name: the legend names the group, with no fieldset frame. */
export const FieldGroup: Story = {
  args: { description: 'Saved with the version.', group: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const group = canvas.getByRole('group', { name: 'Quiet hours' });
    const style = getComputedStyle(group);
    await expect(group).toBe(canvas.getByTestId('group'));
    await expect(style.borderTopWidth).toBe('0px');
    await expect(style.paddingTop).toBe('0px');
    await expect(style.paddingLeft).toBe('0px');
    await expect(style.rowGap).toBe('8px');
    // The browser draws the legend outside the group's flex box: measure the space it really leaves.
    const legend = group.querySelector('legend')!;
    const fields = group.querySelector('legend + *')!;
    await expect(fields.getBoundingClientRect().top - legend.getBoundingClientRect().bottom).toBe(8);
    // The legend's text, not only its box, starts at the heading's left edge.
    await expect(getComputedStyle(legend).paddingLeft).toBe('0px');
    await expect(canvas.getByRole('heading', { name: 'Memory settings' }).getBoundingClientRect().left).toBe(
      legend.getBoundingClientRect().left,
    );
  },
};

/** A section under a tab's own heading takes the next level. */
export const UnderAnotherHeading: Story = {
  args: { description: 'Saved with the version.', headingLevel: 3 },
  render: (args) => (
    <>
      <h2>Memory</h2>
      <Demo {...args} />
    </>
  ),
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole('heading', { name: 'Memory settings', level: 3 })).toBeInTheDocument();
  },
};
