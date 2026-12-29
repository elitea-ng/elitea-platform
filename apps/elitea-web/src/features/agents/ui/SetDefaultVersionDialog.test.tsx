import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { SetDefaultVersionDialog } from './SetDefaultVersionDialog';

describe('SetDefaultVersionDialog', () => {
  it('announces why the version was not set, in the red of text', () => {
    renderWithTheme(
      <SetDefaultVersionDialog
        open
        versionName="v2"
        confirming={false}
        errorMessage="The version was deleted."
        onClose={vi.fn()}
        onConfirm={vi.fn()}
      />,
    );

    expect(screen.getByRole('alert')).toHaveTextContent('The version was deleted.');
    // Not `error.main`: that red is a fill, 3.33:1 on the dark dialog.
    expect(getComputedStyle(screen.getByRole('alert')).color).toBe('var(--el-palette-role-danger)');
  });
});
