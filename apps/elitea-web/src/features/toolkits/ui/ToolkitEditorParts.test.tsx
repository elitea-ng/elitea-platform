import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ToolkitEditorSaveButton } from './ToolkitEditorParts';
import type { ToolkitEditorDeps } from './ToolkitEditorParts';

function renderButton(isCreating: boolean) {
  const createToolkit = vi.fn();
  const saveToolkit = vi.fn();
  const triggerValidation = vi.fn();
  const onBlocked = vi.fn();
  const deps = { renderShell: () => null, createToolkit, saveToolkit } as unknown as ToolkitEditorDeps;
  renderWithTheme(
    <ToolkitEditorSaveButton
      isCreating={isCreating}
      editToolDetail={{ type: 'github', settings: {} }}
      toolkitId={isCreating ? undefined : '7'}
      isDirty
      validationState={{ hasErrors: true, triggerValidation }}
      createProjectId={'00000001-0000-4000-8001-000000000000'}
      saveProjectId={'00000001-0000-4000-8001-000000000000'}
      deps={deps}
      onToolkitCreated={vi.fn()}
      onToolkitSaved={vi.fn()}
      onBlocked={onBlocked}
    />,
  );
  return { createToolkit, saveToolkit, triggerValidation, onBlocked };
}

describe('ToolkitEditorSaveButton — a refused click is answered (issues 2016, 3704)', () => {
  it('a refused Create marks the fields AND says why nothing happened, like Save', async () => {
    const user = userEvent.setup();
    const { createToolkit, triggerValidation, onBlocked } = renderButton(true);
    await user.click(screen.getByRole('button', { name: 'Create' }));
    expect(triggerValidation).toHaveBeenCalledTimes(1);
    expect(onBlocked).toHaveBeenCalledTimes(1);
    expect(createToolkit).not.toHaveBeenCalled();
  });
});
