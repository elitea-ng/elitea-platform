import { act, screen } from '@testing-library/react';
import { http as mswHttp, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createHttpClient } from '@/shared/api/http';
import { resetSupportRefForTests } from '@/shared/api/supportRef';
import { server } from '@/test/setup';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ResultToast } from './ResultToast';

afterEach(() => {
  resetSupportRefForTests();
});

describe('ResultToast', () => {
  it('shows a failure in the error toast, at the top', () => {
    renderWithTheme(
      <ResultToast toast={{ severity: 'error', message: 'It failed' }} onClose={() => {}} testIds={{ error: 'bad', success: 'good' }} />,
    );
    expect(screen.getByTestId('bad').parentElement).toHaveClass('MuiSnackbar-anchorOriginTopCenter');
    expect(screen.queryByTestId('good')).not.toBeInTheDocument();
  });

  it('shows a success in the notice toast, at the bottom', () => {
    renderWithTheme(
      <ResultToast toast={{ severity: 'success', message: 'It worked' }} onClose={() => {}} testIds={{ error: 'bad', success: 'good' }} />,
    );
    expect(screen.getByTestId('good').parentElement).toHaveClass('MuiSnackbar-anchorOriginBottomCenter');
    expect(screen.queryByTestId('bad')).not.toBeInTheDocument();
  });

  it('hides a success and a failure after the duration it was given', () => {
    vi.useFakeTimers();
    try {
      for (const severity of ['success', 'error'] as const) {
        const onClose = vi.fn();
        const { unmount } = renderWithTheme(<ResultToast toast={{ severity, message: 'x' }} onClose={onClose} autoHideDuration={1500} />);
        act(() => {
          vi.advanceTimersByTime(1400);
        });
        expect(onClose, severity).not.toHaveBeenCalled();
        act(() => {
          vi.advanceTimersByTime(200);
        });
        expect(onClose, severity).toHaveBeenCalled();
        unmount();
      }
    } finally {
      vi.useRealTimers();
    }
  });

  it('shows nothing without an outcome', () => {
    renderWithTheme(<ResultToast toast={undefined} onClose={() => {}} />);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('gives a failure the support reference of the request that failed, and a success none', async () => {
    server.use(
      mswHttp.post('*/api/v2/__support__/save', () =>
        HttpResponse.json({ error: 'failed' }, { status: 500, headers: { 'X-Elitea-Support-Ref': 'sr-result0042' } }),
      ),
    );
    await createHttpClient({ baseUrl: '/api/v2' }).post('/__support__/save', {});
    const failed = renderWithTheme(<ResultToast toast={{ severity: 'error', message: 'Not saved' }} onClose={() => {}} />);
    expect(screen.getByTestId('error-toast-support-ref')).toHaveTextContent('Support ref: sr-result0042');
    failed.unmount();
    renderWithTheme(<ResultToast toast={{ severity: 'success', message: 'Saved' }} onClose={() => {}} />);
    expect(screen.queryByTestId('error-toast-support-ref')).not.toBeInTheDocument();
  });
});
