import type { ReactNode } from 'react';

import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { FormProvider, useForm } from 'react-hook-form';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { EditApplicationSaveBar } from './EditApplicationSaveBar';

function WithForm({ children }: { readonly children: ReactNode }): ReactNode {
  const form = useForm({ defaultValues: { name: 'Saved name' } });
  return <FormProvider {...form}>{children}</FormProvider>;
}

function renderBar(isDirty: boolean, onDiscarded = vi.fn()) {
  renderWithTheme(
    <WithForm>
      <EditApplicationSaveBar onSave={vi.fn()} canSave={isDirty} isSaving={false} isDirty={isDirty} onDiscarded={onDiscarded} />
    </WithForm>,
  );
  return { onDiscarded };
}

/*
 * Issue 3396: the edit page reused the create page's bar, so the button next
 * to Save read "Cancel" and stayed enabled with nothing to discard. Legacy's
 * edit bar showed "Discard" (`discard-button`), disabled while clean.
 */
describe('EditApplicationSaveBar', () => {
  it('issue 3396: shows Discard, not Cancel, and keeps it disabled while nothing changed', () => {
    renderBar(false);

    const discard = screen.getByTestId('discard-button');
    expect(discard).toHaveTextContent('Discard');
    expect(discard).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Cancel' })).not.toBeInTheDocument();
  });

  it('enables Discard once there are changes, and runs the discard after the confirmation', async () => {
    const user = userEvent.setup();
    const { onDiscarded } = renderBar(true);

    const discard = screen.getByTestId('discard-button');
    expect(discard).toBeEnabled();
    await user.click(discard);
    const dialog = await screen.findByRole('dialog');
    expect(onDiscarded).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole('button', { name: 'Discard' }));
    expect(onDiscarded).toHaveBeenCalledTimes(1);
  });
});
