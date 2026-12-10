/**
 * The support reference from the RESPONSE HEADER reaches the failure details
 * (ADR-0058 E8.13a, issue 2449): a failed request answered with
 * `X-Elitea-Support-Ref` renders that reference, and Copy copies it.
 */
import { fireEvent, screen } from '@testing-library/react';
import { http as mswHttp, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createHttpClient } from '@/shared/api/http';
import { resetSupportRefForTests, supportRefOf } from '@/shared/api/supportRef';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { FailureReference } from './FailureReference';

afterEach(() => {
  resetSupportRefForTests();
});

describe('FailureReference with a reference from the response header', () => {
  it('renders the header reference in the failure details and copies it', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    server.use(
      mswHttp.post('*/api/v2/__support__/send', () =>
        new HttpResponse('upstream failed', { status: 502, headers: { 'X-Elitea-Support-Ref': 'sr-9f8e7d6c5b4a' } }),
      ),
    );

    const result = await createHttpClient({ baseUrl: '/api/v2' }).post('/__support__/send', { body: { text: 'hi' } });
    if (result.ok) throw new Error('expected a failure');

    renderWithTheme(
      <FailureReference
        messageId="msg-7"
        code="UPSTREAM_UNAVAILABLE"
        supportRef="task-should-lose"
        error={result.error}
      />,
    );

    const refBox = screen.getByTestId('failure-reference');
    expect(refBox).toHaveTextContent('Support ref: sr-9f8e7d6c5b4a');
    fireEvent.click(screen.getByTestId('failure-reference-copy'));
    expect(writeText).toHaveBeenCalledWith('Error code: UPSTREAM_UNAVAILABLE\nSupport ref: sr-9f8e7d6c5b4a\nMessage ID: msg-7');
  });

  it('keeps the no-reference text when the failure carried none', async () => {
    server.use(mswHttp.post('*/api/v2/__support__/send', () => new HttpResponse(null, { status: 500 })));
    const result = await createHttpClient({ baseUrl: '/api/v2' }).post('/__support__/send');
    if (result.ok) throw new Error('expected a failure');

    renderWithTheme(
      <FailureReference
        messageId="welcome"
        code={undefined}
        supportRef={supportRefOf(result.error)}
      />,
    );
    expect(screen.getByTestId('failure-reference')).not.toHaveTextContent('Support ref:');
  });

  it('adds the trace id of a traced failure beside its reference (ADR-0058 E8.20)', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    server.use(
      mswHttp.post('*/api/v2/__support__/traced', () =>
        HttpResponse.json(
          { error: { message: 'failed', type: 'api_error', support_ref: 'sr-9f8e7d6c5b4b', trace_id: '4bf92f3577b34da6a3ce929d0e0e4736' } },
          { status: 502, headers: { 'X-Elitea-Support-Ref': 'sr-9f8e7d6c5b4b' } },
        ),
      ),
    );
    const result = await createHttpClient({ baseUrl: '/api/v2' }).post('/__support__/traced', { body: { text: 'hi' } });
    if (result.ok) throw new Error('expected a failure');

    renderWithTheme(<FailureReference messageId="msg-8" code={undefined} error={result.error} />);

    expect(screen.getByTestId('failure-reference')).toHaveTextContent('Trace ID: 4bf92f3577b34da6a3ce929d0e0e4736');
    fireEvent.click(screen.getByTestId('failure-reference-copy'));
    expect(writeText).toHaveBeenCalledWith('Support ref: sr-9f8e7d6c5b4b\nTrace ID: 4bf92f3577b34da6a3ce929d0e0e4736\nMessage ID: msg-8');
  });
});
