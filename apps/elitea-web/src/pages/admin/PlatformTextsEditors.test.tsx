/**
 * The two editors of Console › Platform texts, without a server: the dialog
 * keeps the placeholders of the built-in text, and the display form checks the
 * schema's limits before it sends anything.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import type { AvailableConfigurationType } from '@/shared/api/configurationsApi';

import { AiInstructionDialog } from './AiInstructionDialog';
import { DisplaySettings } from './DisplaySettings';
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

const TYPES: AvailableConfigurationType[] = [
  {
    type: 'environment_settings',
    config_schema: {
      properties: {
        data: {
          properties: {
            system_sender_name: { type: 'string', default: 'Elitea' },
            error_toast_duration: { type: 'integer', default: 20000, minimum: 5000, maximum: 20000 },
          },
        },
      },
    },
  },
];

describe('DisplaySettings', () => {
  it('refuses a duration outside the schema limits and sends a valid change as numbers', async () => {
    const onSave = vi.fn();
    renderWithTheme(<DisplaySettings types={TYPES} row={undefined} viewOnly={false} isSaving={false} serverError={undefined} onSave={onSave} />);
    const duration = screen.getAllByRole('spinbutton')[0] as HTMLInputElement;
    await userEvent.clear(duration);
    await userEvent.type(duration, '100');
    await userEvent.click(screen.getByTestId('platform-texts-display-save'));
    expect(onSave).not.toHaveBeenCalled();
    await userEvent.clear(duration);
    await userEvent.type(duration, '8000');
    await userEvent.click(screen.getByTestId('platform-texts-display-save'));
    expect(onSave).toHaveBeenCalledWith({ system_sender_name: 'Elitea', error_toast_duration: 8000 });
  });

  it('is read-only in view-only mode', () => {
    renderWithTheme(<DisplaySettings types={TYPES} row={undefined} viewOnly isSaving={false} serverError={undefined} onSave={vi.fn()} />);
    expect(screen.getByTestId('platform-texts-display-save').hasAttribute('disabled')).toBe(true);
  });
});
