import { describe, expect, it, vi } from 'vitest';
import { fireEvent, screen } from '@testing-library/react';

import { i18n } from '@/shared/i18n';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ErrorTrace } from './ErrorTrace';
import { FailureReference } from '@/shared/ui/FailureReference';

describe('ErrorTrace', () => {
  it('renders typed authorization, policy, and validation refusals with refusal status and reason', () => {
    const cases = [
      ['AUTHORIZATION_FAILED', 'Execution authorization failed.', 'Authorization refused', 'authorization'],
      ['CAP_REACHED', 'This run reached its tool-call limit.', 'Request refused by policy', 'policy'],
      ['UNSUPPORTED_CAPABILITY', 'Configuration type is not supported.', 'Request refused', 'validation'],
    ] as const;

    for (const [code, message, title, category] of cases) {
      const { unmount } = renderWithTheme(<ErrorTrace error={message} failureCode={code} />);
      const banner = screen.getByTestId('error-trace');
      expect(banner).toHaveAttribute('data-outcome', 'refusal');
      expect(banner).toHaveAttribute('data-refusal-category', category);
      expect(banner).toHaveTextContent(title);
      expect(banner).toHaveTextContent(message);
      unmount();
    }
  });

  it('replaces a raw refusal code headline with a calm fallback sentence', () => {
    renderWithTheme(<ErrorTrace error="AUTHORIZATION_FAILED" failureCode="AUTHORIZATION_FAILED" />);
    const banner = screen.getByTestId('error-trace');
    expect(banner).toHaveAttribute('data-outcome', 'refusal');
    expect(banner).toHaveTextContent('Authorization refused');
    expect(banner).toHaveTextContent('This run was refused because authorization failed.');
  });

  it('says why a run that an upgrade ended stopped, and that it can be started again', () => {
    renderWithTheme(<ErrorTrace error="The platform was upgraded while this run was open." failureCode="PLATFORM_UPGRADED" />);
    const banner = screen.getByTestId('error-trace');
    expect(banner).toHaveAttribute('data-outcome', 'upgraded');
    expect(banner).toHaveTextContent('Run ended by an upgrade');
    expect(banner).toHaveTextContent('Send your message again to start it again.');
  });

  it('renders CANCELLED as a neutral stopped status', () => {
    renderWithTheme(<ErrorTrace error="Execution was cancelled." failureCode="CANCELLED" />);
    const banner = screen.getByTestId('error-trace');
    expect(banner).toHaveAttribute('data-outcome', 'cancelled');
    expect(banner).toHaveTextContent('Run stopped');
    expect(banner).toHaveTextContent('Execution was cancelled.');
  });

  it('keeps real runtime errors in the error banner', () => {
    renderWithTheme(<ErrorTrace error="The runtime operation failed." failureCode="INTERNAL" />);
    const banner = screen.getByTestId('error-trace');
    expect(banner).toHaveAttribute('data-outcome', 'error');
    expect(banner).toHaveTextContent('The runtime operation failed.');
  });

  it('says in the platform\'s words that a provider quota refusal is not a budget, whatever the raw text (#4904)', () => {
    renderWithTheme(
      <ErrorTrace error="upstream 402: insufficient_quota (engine text)" failureCode="MODEL_PROVIDER_QUOTA_REFUSED" />,
    );
    const banner = screen.getByTestId('error-trace');
    expect(banner).toHaveAttribute('data-outcome', 'error');
    expect(banner).toHaveTextContent(
      'The model provider refused the request because of its own quota or billing. Ask an administrator to check the provider account.',
    );
    expect(banner).not.toHaveTextContent('insufficient_quota');
    expect(banner).not.toHaveTextContent(/budget|usage/i);
  });

  it('words a provider quota refusal from the catalogue of the language', async () => {
    i18n.addResourceBundle('zz-provider-quota', 'translation', { 'chatMessages.error.providerQuotaRefused': 'PROVIDER-XX' }, true, true);
    await i18n.changeLanguage('zz-provider-quota');
    try {
      renderWithTheme(<ErrorTrace error="upstream 402: insufficient_quota" failureCode="MODEL_PROVIDER_QUOTA_REFUSED" />);
      expect(screen.getByTestId('error-trace')).toHaveTextContent('PROVIDER-XX');
    } finally {
      await i18n.changeLanguage('en');
      i18n.removeResourceBundle('zz-provider-quota', 'translation');
    }
  });

  it('keeps untyped errors in the error banner', () => {
    renderWithTheme(<ErrorTrace error="The agent run failed." />);
    const banner = screen.getByTestId('error-trace');
    expect(banner).toHaveAttribute('data-outcome', 'error');
    expect(banner).toHaveTextContent('The agent run failed.');
    expect(screen.queryByTestId('error-trace-code')).not.toBeInTheDocument();
  });

  it('displays typed failureCode and copies supportRef in FailureReference', () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

    renderWithTheme(
      <>
        <ErrorTrace error="Database dependency unavailable." failureCode="DEPENDENCY_UNAVAILABLE" />
        <FailureReference messageId="msg-99" code="DEPENDENCY_UNAVAILABLE" supportRef="exec-abc-123" />
      </>,
    );

    expect(screen.getByTestId('error-trace-code')).toHaveTextContent('DEPENDENCY_UNAVAILABLE');
    const refBox = screen.getByTestId('failure-reference');
    expect(refBox).toHaveTextContent('Error code: DEPENDENCY_UNAVAILABLE');
    expect(refBox).toHaveTextContent('Support ref: exec-abc-123');
    expect(refBox).toHaveTextContent('Message ID: msg-99');

    fireEvent.click(screen.getByTestId('failure-reference-copy'));
    expect(writeText).toHaveBeenCalledWith(
      'Error code: DEPENDENCY_UNAVAILABLE\nSupport ref: exec-abc-123\nMessage ID: msg-99',
    );
  });

  it('displays and copies executionId alongside supportRef, code, and messageId in FailureReference', () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

    renderWithTheme(
      <FailureReference
        messageId="msg-100"
        code="INTERNAL"
        supportRef="sr-feedbeef12345678"
        executionId="exec-xyz-789"
      />,
    );

    const refBox = screen.getByTestId('failure-reference');
    expect(refBox).toHaveTextContent('Error code: INTERNAL');
    expect(refBox).toHaveTextContent('Support ref: sr-feedbeef12345678');
    expect(refBox).toHaveTextContent('Execution ID: exec-xyz-789');
    expect(refBox).toHaveTextContent('Message ID: msg-100');

    fireEvent.click(screen.getByTestId('failure-reference-copy'));
    expect(writeText).toHaveBeenCalledWith(
      'Error code: INTERNAL\nSupport ref: sr-feedbeef12345678\nExecution ID: exec-xyz-789\nMessage ID: msg-100',
    );
  });

  it('filters malformed, multi-line, or oversized identifiers from FailureReference', () => {
    renderWithTheme(
      <FailureReference
        messageId={'msg-1\nforged'}
        code="BAD CODE!"
        supportRef={'s'.repeat(129)}
        executionId="exec_ok-1:v2.0"
      />,
    );

    const refBox = screen.getByTestId('failure-reference');
    expect(refBox).toHaveTextContent('Execution ID: exec_ok-1:v2.0');
    expect(refBox).not.toHaveTextContent('Error code:');
    expect(refBox).not.toHaveTextContent('Support ref:');
    expect(refBox).not.toHaveTextContent('Message ID:');
  });
});
