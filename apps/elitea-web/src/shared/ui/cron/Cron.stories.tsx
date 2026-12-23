import { type ComponentProps, useState } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { CronField, TimeZoneField } from '.';

/** The dialog that owns the schedule keeps the expression. */
function Schedule({ value: initial, onChange, ...rest }: ComponentProps<typeof CronField>) {
  const [value, setValue] = useState(initial);
  return (
    <CronField
      {...rest}
      value={value}
      onChange={(next) => {
        setValue(next);
        onChange(next);
      }}
    />
  );
}

const meta = {
  title: 'shared/ui/Cron',
  component: CronField,
  parameters: { a11y: { test: 'error' } },
  args: { value: '0 0 * * 6', onChange: fn() },
  // A new value from the controls starts the owner again.
  render: (args) => <Schedule key={args.value} {...args} />,
} satisfies Meta<typeof CronField>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The schedule that a new one starts from: the preset, the five fields and the text agree. */
export const Preset: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('combobox', { name: /Preset/ })).toHaveTextContent('Every Saturday at midnight');
    await expect(canvas.getByRole('status')).toHaveTextContent('At 00:00, only on Saturday');
    await expect(canvas.getAllByRole('group')).toHaveLength(5);
    const weekday = within(canvas.getByRole('group', { name: 'Day of week' }));
    await expect(weekday.getByRole('button', { name: 'Specific' })).toHaveAttribute('aria-pressed', 'true');
  },
};

export const ChoosesPresetByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    await expect(canvas.getByRole('combobox', { name: /Preset/ })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(body.getByRole('option', { name: 'Every Saturday at midnight' })).toHaveFocus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await expect(args.onChange).toHaveBeenCalledWith('0 0 1 * *');
    await waitFor(() => expect(canvas.getByRole('status')).toHaveTextContent('At 00:00, on day 1 of the month'));
  },
};

/** One field of each kind. No preset has this expression. */
export const EachKind: Story = {
  args: { value: '*/15 9-17 1,15 * 1-5' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('combobox', { name: /Preset/ })).toHaveTextContent('Custom');
    const pressed = canvas.getAllByRole('button', { pressed: true }).map((button) => button.textContent);
    await expect(pressed).toEqual(['Every N', 'Range', 'Specific', 'Every', 'Range']);
    await expect(canvas.getByRole('status')).toHaveTextContent('or on Monday through Friday');
  },
};

/** A click changes the kind of one field. The other fields keep their values. */
export const ChangesOneField: Story = {
  args: { value: '0 9 * * *' },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const weekday = within(canvas.getByRole('group', { name: 'Day of week' }));
    await userEvent.click(weekday.getByRole('button', { name: 'Range' }));
    await expect(args.onChange).toHaveBeenCalledWith('0 9 * * 0-1');
    await waitFor(() =>
      expect(canvas.getByRole('status')).toHaveTextContent('At 09:00, only on Sunday through Monday'),
    );
  },
};

/**
 * The text says what is wrong, and the fields show the start value.
 *
 * The error colour of the theme has a contrast of 4.04:1 on the page (4.5:1 is necessary). The colour is in the theme, so
 * the check is relaxed for this story only (#4623).
 */
export const Invalid: Story = {
  parameters: { a11y: { test: 'todo' } },
  args: { value: '0 25 * * *' },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole('status')).toHaveTextContent('Invalid hour value: "25"');
  },
};

export const Disabled: Story = {
  args: { disabled: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    for (const box of canvas.getAllByRole('combobox')) await expect(box).toHaveAttribute('aria-disabled', 'true');
    for (const button of canvas.getAllByRole('button')) await expect(button).toBeDisabled();
  },
};

const onZone = fn();

/** Typing filters the zones, the arrow and Enter choose one. */
export const TimeZoneByKeyboard: Story = {
  render: function Zone() {
    const [zone, setZone] = useState('UTC');
    return (
      <TimeZoneField
        value={zone}
        onChange={(next) => {
          setZone(next);
          onZone(next);
        }}
      />
    );
  },
  play: async ({ canvasElement }) => {
    onZone.mockClear();
    const field = within(canvasElement).getByRole('combobox', { name: 'Time zone' });
    await expect(field).toHaveValue('UTC');
    await userEvent.tab();
    await expect(field).toHaveFocus();
    await userEvent.clear(field);
    await userEvent.type(field, 'istanbul');
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await expect(onZone).toHaveBeenCalledWith('Europe/Istanbul');
    await waitFor(() => expect(field).toHaveValue('Europe/Istanbul'));
  },
};
