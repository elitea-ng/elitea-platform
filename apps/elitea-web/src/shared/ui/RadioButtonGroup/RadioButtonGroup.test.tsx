import FormControlLabel from '@mui/material/FormControlLabel';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import { within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { markupOf, renderWithTheme } from '../lib/testTheme';
import { RadioButtonGroup } from '.';

const ITEMS = [
  { value: 'a', label: 'Option A', description: 'The first option.' },
  { value: 'b', label: 'Option B', info: 'Why you might pick B.' },
  { value: 'c', label: 'Option C', disabled: true },
];

// Item A's description sits inside the same <label> as its label text (same
// structure as the baseline), so its computed accessible name is "Option A
// The first option." — matched with a prefix regex rather than an exact
// string. B and C have no description, so their names match exactly.

describe('RadioButtonGroup', () => {
  it('renders one radio per item, named after its label', () => {
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={() => {}}
      />,
    );
    expect(getByRole('radio', { name: /^Option A/ })).toBeInTheDocument();
    expect(getByRole('radio', { name: 'Option B' })).toBeInTheDocument();
    expect(getByRole('radio', { name: 'Option C' })).toBeInTheDocument();
  });

  it('renders each item description', () => {
    const { getByText } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={() => {}}
      />,
    );
    expect(getByText('The first option.')).toBeInTheDocument();
  });

  it('reflects the selected value', () => {
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        value="b"
        onChange={() => {}}
      />,
    );
    expect(getByRole('radio', { name: 'Option B' })).toBeChecked();
    expect(getByRole('radio', { name: /^Option A/ })).not.toBeChecked();
  });

  it('calls onChange with the clicked item value', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={onChange}
      />,
    );
    await user.click(getByRole('radio', { name: /^Option A/ }));
    expect(onChange).toHaveBeenCalledWith('a');
  });

  it('keeps the choice of each group when two groups stand on one page', async () => {
    const user = userEvent.setup();
    const { getByRole } = renderWithTheme(
      <>
        <RadioButtonGroup
          items={ITEMS}
          defaultValue="b"
          onChange={() => {}}
          aria-label="First"
        />
        <RadioButtonGroup
          items={ITEMS}
          defaultValue="b"
          onChange={() => {}}
          aria-label="Second"
        />
      </>,
    );
    const first = within(getByRole('radiogroup', { name: 'First' }));
    const second = within(getByRole('radiogroup', { name: 'Second' }));
    expect(first.getByRole('radio', { name: 'Option B' })).toBeChecked();

    await user.click(second.getByRole('radio', { name: /^Option A/ }));

    expect(second.getByRole('radio', { name: /^Option A/ })).toBeChecked();
    expect(first.getByRole('radio', { name: 'Option B' })).toBeChecked();
  });

  it('reaches each group with Tab, and an arrow key stays in its group', async () => {
    const user = userEvent.setup();
    const two = ITEMS.slice(0, 2);
    const { getByRole } = renderWithTheme(
      <>
        <RadioButtonGroup
          items={two}
          defaultValue="b"
          onChange={() => {}}
          aria-label="First"
        />
        <RadioButtonGroup
          items={two}
          defaultValue="b"
          onChange={() => {}}
          aria-label="Second"
        />
      </>,
    );
    const first = within(getByRole('radiogroup', { name: 'First' }));
    const second = within(getByRole('radiogroup', { name: 'Second' }));

    await user.tab();
    expect(first.getByRole('radio', { name: 'Option B' })).toHaveFocus();
    await user.keyboard('{ArrowDown}');
    expect(first.getByRole('radio', { name: /^Option A/ })).toHaveFocus();
    expect(first.getByRole('radio', { name: /^Option A/ })).toBeChecked();
    expect(second.getByRole('radio', { name: 'Option B' })).toBeChecked();
    await user.tab();
    expect(second.getByRole('radio', { name: 'Option B' })).toHaveFocus();
  });

  it('disables an individual item', () => {
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={() => {}}
      />,
    );
    expect(getByRole('radio', { name: 'Option C' })).toBeDisabled();
    expect(getByRole('radio', { name: /^Option A/ })).not.toBeDisabled();
  });

  it('disables every item when disabled is set', () => {
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={() => {}}
        disabled
      />,
    );
    expect(getByRole('radio', { name: /^Option A/ })).toBeDisabled();
    expect(getByRole('radio', { name: 'Option B' })).toBeDisabled();
  });

  it('wraps rows when wrapRow is set', () => {
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={() => {}}
        wrapRow
      />,
    );
    expect(getByRole('radiogroup').firstElementChild).toHaveStyle({ flexWrap: 'wrap' });
  });

  it('gives the group an accessible name, falling back to a default', () => {
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={() => {}}
      />,
    );
    expect(getByRole('radiogroup', { name: 'Options' })).toBeInTheDocument();
  });

  it('uses a custom aria-label for the group (the aria-labelledby fix)', () => {
    const { getByRole } = renderWithTheme(
      <RadioButtonGroup
        items={ITEMS}
        onChange={() => {}}
        aria-label="Choose an option"
      />,
    );
    expect(getByRole('radiogroup', { name: 'Choose an option' })).toBeInTheDocument();
  });
});

describe('RadioButtonGroup, a column', () => {
  const noop = () => {};

  /**
   * The promise of the column: a screen that moves from the MUI parts keeps its group as it is. The one difference is the
   * ripple of a press and of the keyboard focus, which `BaseCheckbox` turns off in every group.
   */
  it.each(['small', 'medium'] as const)('is the MUI RadioGroup with what stands under an option: %s', (size) => {
    expect(
      markupOf(
        <RadioButtonGroup
          direction="column"
          size={size}
          aria-label="How to hire"
          value="install"
          onChange={noop}
          items={[
            { value: 'install', label: 'Install', testId: 'mode-install', after: <p>Pinned to this version</p> },
            { value: 'fork', label: 'Fork', disabled: true },
          ]}
        />,
      ),
    ).toBe(
      markupOf(
        <RadioGroup aria-label="How to hire" value="install" onChange={noop}>
          <FormControlLabel value="install" control={<Radio size={size} disableRipple />} label="Install" data-testid="mode-install" />
          <p>Pinned to this version</p>
          <FormControlLabel value="fork" control={<Radio size={size} disableRipple />} label="Fork" disabled />
        </RadioGroup>,
      ),
    );
  });

  it('shows the description and the hint of an option', () => {
    const { getByRole } = renderWithTheme(<RadioButtonGroup direction="column" items={ITEMS} onChange={noop} />);
    expect(getByRole('radio', { name: 'Option A The first option.' })).toBeInTheDocument();
    expect(getByRole('radio', { name: 'Option B' }).closest('label')?.querySelector('[aria-hidden="true"]')).not.toBeNull();
  });
});

describe.each(['row', 'column'] as const)('RadioButtonGroup, %s', (direction) => {
  it('takes its name from a heading the person sees, and only from it', () => {
    const { getByRole } = renderWithTheme(
      <>
        <h3 id="rating">Your rating</h3>
        <RadioButtonGroup direction={direction} items={ITEMS} onChange={() => {}} aria-labelledby="rating" />
      </>,
    );
    const group = getByRole('radiogroup', { name: 'Your rating' });
    expect(group).not.toHaveAttribute('aria-label');
  });

  it('puts what stands after an option outside its label, and the test ids on the group and the option', () => {
    const { getByTestId } = renderWithTheme(
      <RadioButtonGroup
        direction={direction}
        aria-label="Mode"
        data-testid="mode"
        items={[{ value: 'a', label: 'A', testId: 'mode-a', after: <a href="#more">More</a> }]}
        onChange={() => {}}
      />,
    );
    expect(getByTestId('mode')).toHaveAttribute('role', 'radiogroup');
    expect(within(getByTestId('mode-a')).getByRole('radio', { name: 'A' })).toBeInTheDocument();
    expect(within(getByTestId('mode-a')).queryByRole('link')).toBeNull();
    expect(within(getByTestId('mode')).getByRole('link', { name: 'More' })).toBeInTheDocument();
  });
});

it('RadioButtonGroup refuses the distances of a row in a column, and two names', () => {
  // @ts-expect-error a column has no gap between columns
  const gap = <RadioButtonGroup direction="column" columnGap="1rem" items={ITEMS} onChange={() => {}} />;
  // @ts-expect-error one name for one group
  const names = <RadioButtonGroup aria-label="A" aria-labelledby="b" items={ITEMS} onChange={() => {}} />;
  expect([gap, names]).toHaveLength(2);
});
