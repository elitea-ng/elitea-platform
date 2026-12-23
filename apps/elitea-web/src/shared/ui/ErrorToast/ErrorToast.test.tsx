import { act, fireEvent, screen } from '@testing-library/react';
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

  it('sits at the top centre, clear of the composer (issue 3911)', () => {
    renderWithTheme(<ErrorToast message="Cannot delete author of the conversation" onClose={() => {}} testId="toast" />);
    // The Snackbar root wraps the Alert directly.
    expect(screen.getByTestId('toast').parentElement).toHaveClass('MuiSnackbar-anchorOriginTopCenter');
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

  it('shows the second failure\'s reference when the open toast keeps the same message', async () => {
    let ref = 'sr-first0001';
    server.use(
      mswHttp.post('*/api/v2/__support__/send', () =>
        HttpResponse.json({ error: 'failed' }, { status: 500, headers: { 'X-Elitea-Support-Ref': ref } }),
      ),
    );
    const client = createHttpClient({ baseUrl: '/api/v2' });
    await client.post('/__support__/send', {});
    renderWithTheme(
      <ErrorToast
        message="Request failed"
        onClose={() => {}}
      />,
    );
    expect(screen.getByTestId('error-toast-support-ref')).toHaveTextContent('sr-first0001');

    ref = 'sr-second002';
    await act(async () => {
      await client.post('/__support__/send', {});
    });
    expect(screen.getByTestId('error-toast-support-ref')).toHaveTextContent('sr-second002');
  });

  it('shows the trace id of a traced failure beside its reference, and copies both (ADR-0058 E8.20)', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    server.use(
      mswHttp.delete('*/api/v2/__support__/traced', () =>
        HttpResponse.json(
          { error: 'failed', code: 'x', support_ref: 'sr-toast0043', trace_id: '4bf92f3577b34da6a3ce929d0e0e4736' },
          { status: 500, headers: { 'X-Elitea-Support-Ref': 'sr-toast0043' } },
        ),
      ),
    );
    await createHttpClient({ baseUrl: '/api/v2' }).delete('/__support__/traced');

    renderWithTheme(<ErrorToast message="Failed to delete" onClose={() => {}} />);

    expect(screen.getByTestId('error-toast-trace-id')).toHaveTextContent('Trace ID: 4bf92f3577b34da6a3ce929d0e0e4736');
    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
    expect(writeText).toHaveBeenCalledWith('sr-toast0043\nTrace ID: 4bf92f3577b34da6a3ce929d0e0e4736');
  });

  it('puts the reference and the trace id on a line each, with Copy beside the two lines', async () => {
    server.use(
      mswHttp.delete('*/api/v2/__support__/lines', () =>
        HttpResponse.json(
          { error: 'failed', trace_id: '4bf92f3577b34da6a3ce929d0e0e4736' },
          { status: 500, headers: { 'X-Elitea-Support-Ref': 'sr-toast0045' } },
        ),
      ),
    );
    await createHttpClient({ baseUrl: '/api/v2' }).delete('/__support__/lines');

    renderWithTheme(<ErrorToast message="Failed to delete" onClose={() => {}} />);

    const lines = [screen.getByText('Support ref: sr-toast0045'), screen.getByTestId('error-toast-trace-id')];
    for (const line of lines) expect(line).toHaveStyle({ display: 'block' });
    // The box of the two lines is not a row: in a row the long trace id squeezed the reference.
    const box = lines[0]?.parentElement as HTMLElement;
    expect(lines[1]?.parentElement).toBe(box);
    expect(box).not.toHaveStyle({ display: 'flex' });
    expect(box).not.toContainElement(screen.getByRole('button', { name: 'Copy' }));
  });

  it('shows no trace id when the body carries none, or one that is not a trace id', async () => {
    server.use(
      mswHttp.delete('*/api/v2/__support__/untraced', () =>
        HttpResponse.json({ error: 'failed', trace_id: 'not-a-trace' }, { status: 500, headers: { 'X-Elitea-Support-Ref': 'sr-toast0044' } }),
      ),
    );
    await createHttpClient({ baseUrl: '/api/v2' }).delete('/__support__/untraced');

    renderWithTheme(<ErrorToast message="Failed again" onClose={() => {}} />);

    expect(screen.getByTestId('error-toast-support-ref')).toHaveTextContent('sr-toast0044');
    expect(screen.queryByTestId('error-toast-trace-id')).not.toBeInTheDocument();
  });
});
