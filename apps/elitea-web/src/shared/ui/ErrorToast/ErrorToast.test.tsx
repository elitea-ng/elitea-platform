import { fireEvent, screen } from '@testing-library/react';
import { http as mswHttp, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createHttpClient } from '@/shared/api/http';
import { resetSupportRefForTests } from '@/shared/api/supportRef';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { ErrorToast } from './ErrorToast';

afterEach(() => {
  resetSupportRefForTests();
});

describe('ErrorToast', () => {
  it('shows the message with the support reference of the request that just failed, and copies it', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    server.use(
      mswHttp.delete('*/api/v2/__support__/thing', () =>
        HttpResponse.json({ error: 'failed' }, { status: 500, headers: { 'X-Elitea-Support-Ref': 'sr-toast0042' } }),
      ),
    );
    await createHttpClient({ baseUrl: '/api/v2' }).delete('/__support__/thing');

    renderWithTheme(
      <ErrorToast
        message="Failed to archive the conversation"
        onClose={() => {}}
      />,
    );

    expect(screen.getByText('Failed to archive the conversation')).toBeInTheDocument();
    expect(screen.getByTestId('error-toast-support-ref')).toHaveTextContent('Support ref: sr-toast0042');
    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
    expect(writeText).toHaveBeenCalledWith('sr-toast0042');
  });

  it('shows no reference when no request failed', () => {
    renderWithTheme(
      <ErrorToast
        message="Something is not right"
        onClose={() => {}}
      />,
    );
    expect(screen.getByText('Something is not right')).toBeInTheDocument();
    expect(screen.queryByTestId('error-toast-support-ref')).not.toBeInTheDocument();
  });
});
