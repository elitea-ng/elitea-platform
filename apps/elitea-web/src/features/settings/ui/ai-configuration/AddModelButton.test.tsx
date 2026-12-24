import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import AddModelButton from './AddModelButton';

async function mount(disabledReason?: string) {
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <AddModelButton disabledReason={disabledReason} /> }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  renderWithTheme(<RouterProvider router={router as never} />);
  return screen.findByRole('button');
}

describe('AddModelButton', () => {
  it('is on when nothing says otherwise', async () => {
    expect(await mount()).toBeEnabled();
  });

  it('is disabled, not hidden, when the deployment keeps models at the platform level', async () => {
    expect(await mount('Ask your administrator.')).toBeDisabled();
    expect(screen.getByTestId('add-model-wrapper')).toBeInTheDocument();
  });
});
