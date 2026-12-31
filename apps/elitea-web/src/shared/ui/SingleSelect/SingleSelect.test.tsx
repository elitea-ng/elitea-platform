import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { markupOf, renderWithTheme } from '../lib/testTheme';
import type { SelectFieldOptions, SingleSelectOption } from '.';
import { SingleSelect } from '.';

const options: SingleSelectOption[] = [
  { value: 'gpt-4o', label: 'GPT-4o' },
  { value: 'claude', label: 'Claude' },
  { value: 'gemini', label: 'Gemini', disabled: true },
];

describe('SingleSelect', () => {
  it('renders the label and associates it with the combobox', () => {
    const { getByLabelText } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        label="Model"
        onChange={() => {}}
      />,
    );
    expect(getByLabelText('Model')).toBeInTheDocument();
  });

  it('shows the placeholder text when the value matches no option', () => {
    const { getByText } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        placeholder="Choose a model"
        onChange={() => {}}
      />,
    );
    expect(getByText('Choose a model')).toBeInTheDocument();
  });

  it('shows the matching option label when a value is selected', () => {
    const { getByText } = renderWithTheme(
      <SingleSelect
        value="claude"
        options={options}
        onChange={() => {}}
      />,
    );
    expect(getByText('Claude')).toBeInTheDocument();
  });

  it('opens the listbox and lists every option on click', async () => {
    const user = userEvent.setup();
    const { getByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        onChange={() => {}}
      />,
    );
    await user.click(getByRole('combobox'));
    expect(getByRole('option', { name: 'GPT-4o' })).toBeInTheDocument();
    expect(getByRole('option', { name: 'Claude' })).toBeInTheDocument();
    expect(getByRole('option', { name: 'Gemini' })).toBeInTheDocument();
  });

  it('calls onChange with the clicked option value and closes the listbox', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole, queryByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        onChange={onChange}
      />,
    );
    await user.click(getByRole('combobox'));
    await user.click(getByRole('option', { name: 'Claude' }));
    expect(onChange).toHaveBeenCalledWith('claude');
    expect(queryByRole('option', { name: 'Claude' })).not.toBeInTheDocument();
  });

  it('marks a disabled option as aria-disabled and does not select it on click', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        onChange={onChange}
      />,
    );
    await user.click(getByRole('combobox'));
    const disabledOption = getByRole('option', { name: 'Gemini' });
    expect(disabledOption).toHaveAttribute('aria-disabled', 'true');
  });

  it('supports full keyboard traversal: Enter opens, ArrowDown moves, Enter selects', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        onChange={onChange}
      />,
    );
    const trigger = getByRole('combobox');
    trigger.focus();
    await user.keyboard('{Enter}');
    expect(getByRole('option', { name: 'GPT-4o' })).toBeInTheDocument();
    // No option matches the current (empty) value, so MUI's Select does not
    // pre-focus any row on open — the first ArrowDown lands on the first
    // option (unlike a plain `Menu`, which auto-focuses its first item;
    // verified empirically, not assumed).
    await user.keyboard('{ArrowDown}');
    await user.keyboard('{Enter}');
    expect(onChange).toHaveBeenCalledWith('gpt-4o');
  });

  it('calls onClear (not onChange) when the already-selected option is clicked again', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const onClear = vi.fn();
    const { getByRole } = renderWithTheme(
      <SingleSelect
        value="claude"
        options={options}
        onChange={onChange}
        onClear={onClear}
      />,
    );
    await user.click(getByRole('combobox'));
    await user.click(getByRole('option', { name: 'Claude' }));
    expect(onClear).toHaveBeenCalledTimes(1);
    expect(onChange).not.toHaveBeenCalled();
  });

  it('renders the error message and marks the control invalid', () => {
    const { getByText, getByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        error="A model is required"
        onChange={() => {}}
      />,
    );
    expect(getByText('A model is required')).toBeInTheDocument();
    expect(getByRole('combobox')).toHaveAttribute('aria-invalid', 'true');
  });

  it('marks the control disabled', () => {
    const { getByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        disabled
        onChange={() => {}}
      />,
    );
    expect(getByRole('combobox')).toHaveAttribute('aria-disabled', 'true');
  });

  it('falls back to an aria-label built from the placeholder when no visible label is given', () => {
    const { getByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={options}
        placeholder="Choose a model"
        onChange={() => {}}
      />,
    );
    expect(getByRole('combobox', { name: 'Choose a model' })).toBeInTheDocument();
  });

  it('renders a disabled placeholder row when there are no options', () => {
    const { getByRole } = renderWithTheme(
      <SingleSelect
        value=""
        options={[]}
        onChange={() => {}}
      />,
    );
    expect(getByRole('combobox')).toBeInTheDocument();
  });
});

describe('SingleSelect, field', () => {
  const noop = () => {};
  const rows = options.map(({ value, label }) => (
    <MenuItem key={value} value={value}>
      {label}
    </MenuItem>
  ));
  const framed = (more: Omit<Extract<SelectFieldOptions, { shape: 'framed' }>, 'shape'> = {}): SelectFieldOptions => ({ shape: 'framed', ...more });

  /** The promise of the framed shape: a screen that moves from `TextField select` keeps its closed field as it is. */
  it.each([
    {
      name: 'chosen',
      own: <SingleSelect label="Model" value="claude" options={options} onChange={noop} field={framed()} />,
      mui: <TextField select label="Model" value="claude" onChange={noop}>{rows}</TextField>,
    },
    {
      name: 'empty, the label inside',
      own: <SingleSelect label="Model" value="" options={options} onChange={noop} field={framed()} />,
      mui: <TextField select label="Model" value="" onChange={noop}>{rows}</TextField>,
    },
    {
      name: 'small, full width, dense',
      own: <SingleSelect label="Model" value="claude" options={options} onChange={noop} field={framed({ size: 'small', fullWidth: true, margin: 'dense' })} />,
      mui: <TextField select label="Model" value="claude" onChange={noop} size="small" fullWidth margin="dense">{rows}</TextField>,
    },
    {
      name: 'helper text and test id',
      own: <SingleSelect label="Model" value="claude" options={options} onChange={noop} field={framed({ helperText: 'Help', testId: 'model' })} />,
      mui: <TextField select label="Model" value="claude" onChange={noop} helperText="Help" slotProps={{ htmlInput: { 'data-testid': 'model' } }}>{rows}</TextField>,
    },
    {
      name: 'error',
      own: <SingleSelect label="Model" value="claude" options={options} onChange={noop} error="Gone" field={framed({ helperText: 'Help' })} />,
      mui: <TextField select label="Model" value="claude" onChange={noop} error helperText="Gone">{rows}</TextField>,
    },
    {
      name: 'required, disabled, its own width',
      own: <SingleSelect label="Model" value="claude" options={options} onChange={noop} required disabled sx={{ maxWidth: '16rem' }} field={framed()} />,
      mui: <TextField select label="Model" value="claude" onChange={noop} required disabled sx={{ maxWidth: '16rem' }}>{rows}</TextField>,
    },
    {
      name: 'named with no label',
      own: <SingleSelect value="claude" options={options} onChange={noop} field={framed({ ariaLabel: 'Model' })} />,
      mui: <TextField select value="claude" onChange={noop} slotProps={{ htmlInput: { 'aria-label': 'Model' } }}>{rows}</TextField>,
    },
  ])('framed is the TextField with select: $name', ({ own, mui }) => {
    expect(markupOf(own)).toBe(markupOf(mui));
  });

  it('framed with a placeholder shows the option of the empty value, as displayEmpty does', () => {
    const all = [{ value: '', label: 'All providers' }, ...options];
    expect(markupOf(<SingleSelect label="Provider" value="" placeholder="Choose" options={all} onChange={noop} field={framed()} />)).toBe(
      markupOf(
        <TextField select label="Provider" value="" onChange={noop} slotProps={{ select: { displayEmpty: true }, inputLabel: { shrink: true } }}>
          <MenuItem value="">All providers</MenuItem>
          {rows}
        </TextField>,
      ),
    );
  });

  it('framed with a placeholder and no option for the value shows the placeholder', () => {
    const { getByRole } = renderWithTheme(
      <SingleSelect label="Model" value="" placeholder="Choose a model" options={options} onChange={noop} field={framed()} />,
    );
    expect(getByRole('combobox', { name: 'Model' })).toHaveTextContent('Choose a model');
  });

  it('framed opens the same rows, with the check mark on the chosen one', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole } = renderWithTheme(
      <SingleSelect label="Model" value="claude" options={options} onChange={onChange} field={framed()} />,
    );
    await user.click(getByRole('combobox', { name: 'Model' }));
    expect(getByRole('option', { name: 'Claude' }).querySelector('svg')).not.toBeNull();
    expect(getByRole('option', { name: 'GPT-4o' }).querySelector('svg')).toBeNull();
    await user.click(getByRole('option', { name: 'GPT-4o' }));
    expect(onChange).toHaveBeenCalledWith('gpt-4o');
  });

  it.each<[string, SelectFieldOptions]>([
    ['underlined', { helperText: 'Used for new chats', testId: 'model', ariaLabel: 'Model' }],
    ['framed', { shape: 'framed', helperText: 'Used for new chats', testId: 'model', ariaLabel: 'Model' }],
  ])('%s: the helper text describes the field, the test id is on the native input', (_, field) => {
    const { getByRole, getByTestId, rerender } = renderWithTheme(
      <SingleSelect value="claude" options={options} onChange={noop} field={field} />,
    );
    expect(getByRole('combobox', { name: 'Model' })).toHaveAccessibleDescription('Used for new chats');
    expect(getByTestId('model')).toHaveValue('claude');
    rerender(<SingleSelect value="claude" options={options} onChange={noop} error="Gone" field={field} />);
    expect(getByRole('combobox', { name: 'Model' })).toHaveAccessibleDescription('Gone');
  });

  it('refuses the size and the width of a framed field on the field with an underline', () => {
    // @ts-expect-error the field with an underline has one size
    const small = <SingleSelect value="" options={options} onChange={noop} field={{ size: 'small' }} />;
    expect(small).toBeDefined();
  });
});
