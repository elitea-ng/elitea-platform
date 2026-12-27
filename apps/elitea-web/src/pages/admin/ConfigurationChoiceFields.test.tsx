/**
 * The fields of a Configuration form that come from a closed set, the grid of
 * the circuit breaker and the group titles (issue 4788). Each test asserts what
 * the control PRODUCED (the value sent), never a list of ids in the client.
 */
import { useState } from 'react';
import { describe, expect, it } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { blocksOf, ConfigurationSectionForm, fieldsWithGroupTitles } from './ConfigurationSectionForm';
import { ChoiceListField, chosenOptions, NumberField, choiceLabel, splitUnit } from './ConfigurationChoiceFields';
import type { AdminConfigField } from './api/adminConfigurationApi';
import { widgetFor } from './configurationFields';

const CATEGORIES: AdminConfigField = {
  key: 'enabled_categories',
  type: 'array',
  title: 'Recorded categories',
  items: { type: 'string', enum: ['access', 'content', 'platform', 'tool'] },
  enum_labels: { access: 'Access', content: 'Content', platform: 'Platform', tool: 'Tool' },
  enum_locked: { platform: 'Always on: it holds the signals that cannot be turned off.' },
};

const MODE: AdminConfigField = {
  key: 'mode',
  type: 'string',
  title: 'Mode',
  enum: ['open', 'allowlist'],
  enum_labels: { open: 'Any public host', allowlist: 'Only listed hosts' },
};

function Harness({ fields, initial }: { readonly fields: readonly AdminConfigField[]; readonly initial: Record<string, unknown> }) {
  const [values, setValues] = useState(initial);
  return (
    <>
      <ConfigurationSectionForm
        fields={fields}
        values={values}
        disabled={false}
        onChange={(key, next) => {
          setValues((held) => ({ ...held, [key]: next }));
        }}
      />
      <output data-testid="values">{JSON.stringify(values)}</output>
    </>
  );
}

const sent = () => JSON.parse(screen.getByTestId('values').textContent ?? '{}') as Record<string, unknown>;

describe('a list drawn from a closed set', () => {
  it('is a group of checkboxes, not free text', () => {
    expect(widgetFor(CATEGORIES)).toBe('choices');
    render(<Harness fields={[CATEGORIES]} initial={{ enabled_categories: ['platform', 'access'] }} />);
    expect(screen.queryByRole('textbox')).toBeNull();
    expect(screen.getAllByRole('checkbox').map((box) => box.closest('label')?.textContent)).toEqual([
      'Access',
      'Content',
      'Platform',
      'Tool',
    ]);
  });

  it('keeps a locked value chosen and fixed, with the reason beside it', async () => {
    render(<Harness fields={[CATEGORIES]} initial={{ enabled_categories: [] }} />);
    const platform = screen.getByRole('checkbox', { name: 'Platform' });
    expect(platform).toBeChecked();
    expect(platform).toBeDisabled();
    expect(screen.getByText(/Always on/)).toBeInTheDocument();

    await userEvent.click(screen.getByRole('checkbox', { name: 'Tool' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Access' }));
    // The saved value keeps the server's order, and the locked value is in it.
    expect(sent()['enabled_categories']).toEqual(['access', 'platform', 'tool']);
    await userEvent.click(screen.getByRole('checkbox', { name: 'Tool' }));
    expect(sent()['enabled_categories']).toEqual(['access', 'platform']);
  });

  it('never drops a locked value, whatever is asked', () => {
    expect(chosenOptions(CATEGORIES, ['access', 'platform'], 'platform', false)).toEqual(['access', 'platform']);
  });
});

describe('a choice', () => {
  it('shows the name of each value and stores the value itself', async () => {
    render(<Harness fields={[MODE]} initial={{ mode: 'open' }} />);
    await userEvent.click(screen.getByRole('combobox', { name: 'Mode' }));
    const options = screen.getAllByRole('option').map((option) => option.textContent);
    expect(options).toEqual(['Any public host', 'Only listed hosts']);
    await userEvent.click(screen.getByRole('option', { name: 'Only listed hosts' }));
    expect(sent()['mode']).toBe('allowlist');
  });

  it('shows the word in sentence case when the server names no value', () => {
    expect(choiceLabel({ key: 'k', type: 'string', title: 'K' }, 'approved_only')).toBe('Approved only');
  });
});

describe('a number', () => {
  it('splits a unit from its label and shows it beside a narrow box', () => {
    expect(splitUnit('Longest run (seconds)')).toEqual({ name: 'Longest run', unit: 'seconds' });
    expect(splitUnit('Window')).toEqual({ name: 'Window', unit: undefined });
    render(<Harness fields={[{ key: 'n', type: 'integer', title: 'Longest run (seconds)' }]} initial={{ n: 60 }} />);
    expect(screen.getByRole('spinbutton', { name: 'Longest run' })).toHaveValue(60);
    expect(screen.getByText('seconds')).toBeInTheDocument();
  });
});

describe('fields that form a grid', () => {
  const cell = (row: string, column: string, key: string): AdminConfigField => ({
    key,
    type: 'integer',
    title: `${column}: ${row}`,
    table: { name: 'Limits by risk tier', row, column, help: `Help of ${row}.` },
  });
  const GRID = [
    { key: 'enabled', type: 'boolean', title: 'Turned on' } satisfies AdminConfigField,
    cell('Error rate (%)', 'Low', 'low_rate'),
    cell('Runs per hour', 'Low', 'low_runs'),
    cell('Error rate (%)', 'High', 'high_rate'),
    cell('Runs per hour', 'High', 'high_runs'),
  ];

  it('is one table with a row per rule and a column per tier, and the help of a rule under its name', async () => {
    renderWithQueryAndTheme(<Harness fields={GRID} initial={{ enabled: true, low_rate: 50, low_runs: 0, high_rate: 20, high_runs: 5 }} />);
    const table = screen.getByRole('table', { name: 'Limits by risk tier' });
    expect(within(table).getAllByRole('columnheader').map((cellNode) => cellNode.textContent)).toEqual(['', 'Low', 'High']);
    expect(within(table).getByText('Error rate (%)')).toBeInTheDocument();
    expect(within(table).getByText('Help of Runs per hour.')).toBeInTheDocument();
    expect(screen.getByRole('spinbutton', { name: 'Runs per hour — Low' })).toHaveAccessibleDescription('Help of Runs per hour.');
    expect(screen.queryByText('0 turns a rule off.')).toBeNull();

    const highRate = within(table).getByRole('spinbutton', { name: 'Error rate (%) — High' });
    expect(highRate).toHaveValue(20);
    await userEvent.clear(highRate);
    await userEvent.type(highRate, '35');
    expect(sent()['high_rate']).toBe(35);
    expect(sent()['low_rate']).toBe(50);
  });
});

describe('group titles', () => {
  const field = (key: string, group?: string): AdminConfigField => ({ key, type: 'string', title: key, ...(group === undefined ? {} : { group }) });

  it('show once per run of a group, and only when the section has more than five fields', () => {
    const six = [field('a', 'One'), field('b', 'One'), field('c', 'Two'), field('d', 'Two'), field('e', 'Two'), field('f', 'One')];
    expect(fieldsWithGroupTitles(six).map((entry) => entry.title)).toEqual(['One', undefined, 'Two', undefined, undefined, 'One']);
    expect(fieldsWithGroupTitles(six.slice(0, 5)).map((entry) => entry.title)).toEqual([undefined, undefined, undefined, undefined, undefined]);
  });
});

describe('a stored entry the closed set no longer offers', () => {
  const field = {
    key: 'cats',
    type: 'array',
    title: 'Categories',
    items: { type: 'string', enum: ['platform', 'payment'] },
    enum_locked: { platform: 'Always on.' },
  } as never;

  it('is kept by a save and shown as a ticked entry the person can remove', async () => {
    const changes: unknown[] = [];
    render(
      <ChoiceListField field={field} value={['platform', 'old_kind']} disabled={false} onChange={(_key, next) => changes.push(next)} />,
    );
    const old = screen.getByRole('checkbox', { name: 'old_kind' });
    expect(old).toBeChecked();
    expect(old).toHaveAccessibleDescription('old_kind: Not offered any more');
    await userEvent.click(screen.getByRole('checkbox', { name: 'Payment' }));
    expect(changes.at(-1)).toEqual(['platform', 'payment', 'old_kind']);
    await userEvent.click(old);
    expect(changes.at(-1)).toEqual(['platform']);
  });

  it('gives the locked entry its reason as a description', () => {
    render(<ChoiceListField field={field} value={[]} disabled={false} onChange={() => undefined} />);
    expect(screen.getByRole('checkbox', { name: 'Platform' })).toHaveAccessibleDescription('Always on.');
  });
});

describe('number fields of one group', () => {
  const num = (key: string, group: string): AdminConfigField => ({ key, type: 'integer', title: key, group });

  it('stand side by side as one block, and a new group title starts a new block', () => {
    const entries = fieldsWithGroupTitles([num('a', 'One'), num('b', 'One'), num('c', 'One'), num('d', 'Two'), num('e', 'Two'), num('f', 'Two')]);
    const blocks = blocksOf(entries);
    expect(blocks.map((block) => block.fields.map((entry) => entry.key))).toEqual([['a', 'b', 'c'], ['d', 'e', 'f']]);
    expect(blocks.every((block) => block.numbers)).toBe(true);
  });

  it('keep a text field out of the run', () => {
    const text: AdminConfigField = { key: 't', type: 'string', title: 't' };
    const blocks = blocksOf(fieldsWithGroupTitles([{ key: 'a', type: 'integer', title: 'a' }, text, { key: 'b', type: 'integer', title: 'b' }]));
    expect(blocks.map((block) => block.numbers)).toEqual([true, false, true]);
  });

  it('give the help the width of the text, not of the small box', () => {
    render(<NumberField field={{ key: 'n', type: 'integer', title: 'Longest run (seconds)', description: 'Stops a run after this long.' }} value={60} disabled={false} onChange={() => undefined} />);
    expect(screen.getByRole('spinbutton', { name: 'Longest run' })).toHaveAccessibleDescription('Stops a run after this long.');
  });
});
