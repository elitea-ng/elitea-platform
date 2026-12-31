import { useState } from 'react';

import { fireEvent, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import type { SelectFieldOptions } from '../SingleSelect';
import { MultiSelect, type MultiSelectProps } from '.';

const OPTIONS = [
  { value: 'read', label: 'Read' },
  { value: 'write', label: 'Write' },
  { value: 'delete', label: 'Delete', disabled: true },
];

/** The field with its state, as a screen holds it. */
function Held({ onChange, value, ...rest }: Partial<MultiSelectProps>) {
  const [held, setHeld] = useState(value ?? []);
  return (
    <MultiSelect
      label="Tools"
      options={OPTIONS}
      {...rest}
      value={held}
      onChange={(next) => {
        setHeld(next);
        onChange?.(next);
      }}
    />
  );
}

describe.each<[string, SelectFieldOptions]>([
  ['underlined', {}],
  ['framed', { shape: 'framed' }],
])('MultiSelect, %s', (_, field) => {
  it('adds and takes away values, and the list stays open', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole } = renderWithTheme(<Held field={field} value={['read']} onChange={onChange} />);
    await user.click(getByRole('combobox', { name: 'Tools' }));
    await user.click(getByRole('option', { name: 'Write' }));
    expect(onChange).toHaveBeenLastCalledWith(['read', 'write']);
    await user.click(getByRole('option', { name: 'Read' }));
    expect(onChange).toHaveBeenLastCalledWith(['write']);
    expect(getByRole('listbox')).toHaveAttribute('aria-multiselectable', 'true');
  });

  it('marks each chosen row with the check mark and has no field inside a row', async () => {
    const user = userEvent.setup();
    const { getByRole } = renderWithTheme(<Held field={field} value={['read', 'write']} />);
    await user.click(getByRole('combobox', { name: 'Tools' }));
    for (const name of ['Read', 'Write']) {
      expect(getByRole('option', { name, selected: true }).querySelector('svg')).not.toBeNull();
    }
    expect(getByRole('option', { name: 'Delete', selected: false }).querySelector('svg')).toBeNull();
    expect(getByRole('listbox').querySelector('input')).toBeNull();
  });

  it('a press on a chip leaves the list closed, and its button removes it', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole, queryByRole } = renderWithTheme(<Held field={field} value={['read', 'write']} onChange={onChange} />);
    const chip = within(getByRole('combobox')).getByRole('button', { name: 'Read' });
    await user.click(chip);
    expect(queryByRole('listbox')).toBeNull();
    await user.click(chip.querySelector('svg') as SVGElement);
    expect(onChange).toHaveBeenCalledWith(['write']);
    expect(queryByRole('listbox')).toBeNull();
  });

  it('Backspace on a chip removes it, and the focus goes to the field', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole } = renderWithTheme(<Held field={field} value={['read']} onChange={onChange} />);
    await user.tab();
    expect(getByRole('combobox')).toHaveFocus();
    await user.tab();
    expect(within(getByRole('combobox')).getByRole('button', { name: 'Read' })).toHaveFocus();
    await user.keyboard('{Backspace}');
    expect(onChange).toHaveBeenCalledWith([]);
    expect(getByRole('combobox')).toHaveFocus();
  });

  it.each(['{Enter}', ' '])('the key «%s» on a chip leaves the list closed', async (key) => {
    const user = userEvent.setup();
    const { getByRole, queryByRole } = renderWithTheme(<Held field={field} value={['read']} />);
    await user.tab();
    expect(getByRole('combobox')).toHaveFocus();
    await user.tab();
    await user.keyboard(key);
    expect(queryByRole('listbox')).toBeNull();
    expect(within(getByRole('combobox')).getByRole('button', { name: 'Read' })).toHaveFocus();
  });

  it('hands over an array when the browser fills the native input', () => {
    const onChange = vi.fn();
    const { getByTestId } = renderWithTheme(<Held field={{ ...field, testId: 'tools' }} onChange={onChange} />);
    fireEvent.change(getByTestId('tools'), { target: { value: 'write' } });
    expect(onChange).toHaveBeenCalledWith(['write']);
  });

  it('shows a value that is there twice once', () => {
    const chips = renderWithTheme(<Held field={field} value={['read', 'read']} />);
    expect(within(chips.getByRole('combobox')).getAllByRole('button')).toHaveLength(1);
    chips.unmount();
    const text = renderWithTheme(<Held field={field} value={['read', 'read']} display="text" />);
    expect(text.getByRole('combobox')).not.toHaveTextContent('Read, Read');
  });

  it('shows a value that no option has as itself', () => {
    const { getByRole } = renderWithTheme(<Held field={field} value={['old-tool']} />);
    expect(within(getByRole('combobox')).getByRole('button', { name: 'old-tool' })).toBeInTheDocument();
  });

  it('text: the labels in one line, with no button', () => {
    const { getByRole } = renderWithTheme(<Held field={field} value={['read', 'write']} display="text" />);
    expect(getByRole('combobox')).toHaveTextContent('Read, Write');
    expect(within(getByRole('combobox')).queryByRole('button')).toBeNull();
  });

  it('disabled: a chip has no button', () => {
    const { getByRole } = renderWithTheme(<Held field={field} value={['read']} disabled />);
    expect(getByRole('combobox')).toHaveAttribute('aria-disabled', 'true');
    expect(within(getByRole('combobox')).queryByRole('button')).toBeNull();
  });

  it('empty: shows the placeholder', () => {
    const { getByRole } = renderWithTheme(<Held field={field} placeholder="Choose tools" />);
    expect(getByRole('combobox')).toHaveTextContent('Choose tools');
  });

  it('says when the list opens and closes', async () => {
    const user = userEvent.setup();
    const onOpen = vi.fn();
    const onClose = vi.fn();
    const { getByRole } = renderWithTheme(<Held field={field} onOpen={onOpen} onClose={onClose} />);
    await user.click(getByRole('combobox'));
    // No event of the library: a caller can hand over a function of its own with an optional argument.
    expect(onOpen.mock.calls).toEqual([[]]);
    await user.keyboard('{Escape}');
    expect(onClose.mock.calls).toEqual([[]]);
  });

  it('an error marks the field and takes the place of the helper text', () => {
    const { getByRole, queryByText } = renderWithTheme(
      <Held field={{ ...field, helperText: 'Any number' }} error="Choose a tool" />,
    );
    expect(getByRole('combobox')).toHaveAttribute('aria-invalid', 'true');
    expect(getByRole('combobox')).toHaveAccessibleDescription('Choose a tool');
    expect(queryByText('Any number')).toBeNull();
  });
});

it('a framed field with nothing chosen and no placeholder is empty', () => {
  const { getByRole } = renderWithTheme(<Held field={{ shape: 'framed' }} />);
  expect(getByRole('combobox')).not.toHaveTextContent(/None/);
});
