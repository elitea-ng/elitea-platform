/**
 * The editor of Console › AI instructions, without a server: the dialog
 * keeps the placeholders of the built-in text.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { AiInstructionDialog } from './AiInstructionDialog';
import type { InstructionRow } from './platformTextsModel';

const ROW: InstructionRow = {
  key: 'edit_application_draft',
  rowId: '7',
  label: 'Edit application draft',
  text: 'Custom {current_config}',
  builtIn: 'Built-in {current_config} and {skills}',
  changed: true,
  usedIn: 'Agents and skills: Edit with AI',
};

describe('AiInstructionDialog', () => {
  it('cannot save a text that lost a placeholder, and names it', async () => {
    const onSave = vi.fn();
    renderWithTheme(<AiInstructionDialog row={ROW} isSaving={false} serverError={undefined} onClose={vi.fn()} onSave={onSave} />);
    const field = screen.getByLabelText('Instruction text');
    await userEvent.clear(field);
    await userEvent.type(field, 'No placeholders here');
    expect(screen.getByTestId('platform-texts-missing-placeholders').textContent).toContain('{current_config}, {skills}');
    expect(screen.getByRole('button', { name: 'Save' }).hasAttribute('disabled')).toBe(true);
    expect(onSave).not.toHaveBeenCalled();
  });

  it('resets to the built-in text and saves it', async () => {
    const onSave = vi.fn();
    renderWithTheme(<AiInstructionDialog row={ROW} isSaving={false} serverError={undefined} onClose={vi.fn()} onSave={onSave} />);
    await userEvent.click(screen.getByTestId('platform-texts-dialog-reset'));
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(onSave).toHaveBeenCalledWith(ROW.builtIn);
  });
});
