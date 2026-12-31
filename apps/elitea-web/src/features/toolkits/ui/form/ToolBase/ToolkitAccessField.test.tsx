import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ToolBaseProperty } from './ToolBaseProperty';
import type { ToolBasePropertyProps } from './ToolBaseProperty';
import { accessOf, toolsWithinAccess } from './toolkitAccess';
import type { ToolPropertySchema } from './types';

const access: ToolPropertySchema = {
  title: 'Access',
  type: 'string',
  enum: ['read_only', 'read_write'],
  default: 'read_only',
  ui_component: 'toolkit_access',
  change_tools: ['send_mail', 'move_message'],
  permissions: { read_only: ['Mail.Read'], read_write: ['Mail.ReadWrite', 'Mail.Send'] },
};

function props(settings: Readonly<Record<string, unknown>>, editField = vi.fn()): ToolBasePropertyProps {
  return {
    field: { key: 'access', schema: access, required: false },
    formState: { toolErrors: {}, showValidation: false, setToolErrors: vi.fn() },
    settings,
    editField,
    handleInputChange: () => vi.fn(),
  };
}

describe('the Access field of a toolkit', () => {
  it('shows a toolkit with no stored value as read only, and names the permission it needs', () => {
    const { getByRole, getByText } = renderWithTheme(<ToolBaseProperty {...props({})} />);
    expect(getByRole('combobox', { name: /Access/ })).toHaveTextContent('Read only');
    expect(getByText(/can only read\. The credential needs these permissions: Mail\.Read\./)).toBeInTheDocument();
  });

  it('shows a toolkit that is older than the setting with the access its type says', () => {
    const older = { ...props({}), field: { key: 'access', schema: { ...access, absent: 'read_write' }, required: false } };
    const { getByRole } = renderWithTheme(<ToolBaseProperty {...older} />);
    expect(getByRole('combobox', { name: /Access/ })).toHaveTextContent('Read and write');
  });

  it('names the permissions of read and write', () => {
    const { getByRole, getByText } = renderWithTheme(<ToolBaseProperty {...props({ access: 'read_write' })} />);
    expect(getByRole('combobox', { name: /Access/ })).toHaveTextContent('Read and write');
    expect(getByText(/Mail\.ReadWrite, Mail\.Send/)).toBeInTheDocument();
  });

  it('stores read and write and leaves the selected tools alone', async () => {
    const editField = vi.fn();
    const { getByRole } = renderWithTheme(<ToolBaseProperty {...props({ selected_tools: ['list_messages'] }, editField)} />);
    await userEvent.click(getByRole('combobox', { name: /Access/ }));
    await userEvent.click(getByRole('option', { name: 'Read and write' }));
    expect(editField.mock.calls).toEqual([['settings.access', 'read_write']]);
  });

  it('takes the tools that change something out of the selection with read only', async () => {
    const editField = vi.fn();
    const settings = { access: 'read_write', selected_tools: ['list_messages', 'send_mail'] };
    const { getByRole } = renderWithTheme(<ToolBaseProperty {...props(settings, editField)} />);
    await userEvent.click(getByRole('combobox', { name: /Access/ }));
    await userEvent.click(getByRole('option', { name: 'Read only' }));
    expect(editField.mock.calls).toEqual([
      ['settings.access', 'read_only'],
      ['settings.selected_tools', ['list_messages']],
    ]);
  });
});

describe('toolsWithinAccess', () => {
  const schema = { properties: { access } };
  const tools = ['list_messages', 'send_mail'];

  it('offers the change tools only with an exact read and write', () => {
    for (const value of [undefined, null, 'read_only', 'READ_WRITE', true]) {
      expect(accessOf(access, value)).toBe('read_only');
      expect(toolsWithinAccess(schema, { access: value }, tools)).toEqual(['list_messages']);
    }
    expect(toolsWithinAccess(schema, { access: 'read_write' }, tools)).toEqual(tools);
  });

  it('takes no value as the type says, and any unknown value as read only', () => {
    const older = { ...access, absent: 'read_write' };
    for (const value of [undefined, null, 'read_write']) expect(accessOf(older, value)).toBe('read_write');
    for (const value of ['', 'READ_WRITE', true, 'read_only']) expect(accessOf(older, value)).toBe('read_only');
    expect(toolsWithinAccess({ properties: { access: older } }, {}, tools)).toEqual(tools);
  });

  it('offers every tool of a type with no Access setting, also when a setting is called access', () => {
    expect(toolsWithinAccess({ properties: {} }, {}, tools)).toEqual(tools);
    expect(toolsWithinAccess({ properties: { access: { type: 'string' } } }, {}, tools)).toEqual(tools);
  });
});
