import { fireEvent } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { ToolListError } from '.';

describe('ToolListError', () => {
  // Issue 3954: a refusal with a stated reason says it, and one a read again cannot fix offers no retry.
  it('names a stated failure and drops the retry when reading again cannot help', () => {
    const { getByText, queryByRole } = renderWithTheme(<ToolListError onRetry={vi.fn()} failure={{ message: 'This MCP has no server URL.', retryable: false }} />);

    expect(getByText('This MCP has no server URL.')).toBeInTheDocument();
    expect(queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument();
  });

  it('keeps the retry for a stated failure that may heal', () => {
    const { getByRole } = renderWithTheme(<ToolListError onRetry={vi.fn()} failure={{ message: 'The server did not answer.', retryable: true }} />);
    expect(getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });

  it('names the failure and offers a retry', () => {
    const onRetry = vi.fn();
    const { getByTestId, getByText, getByRole } = renderWithTheme(<ToolListError onRetry={onRetry} />);

    expect(getByTestId('tool-list-error')).toBeInTheDocument();
    expect(getByText('The tool list did not load. Try again.')).toBeInTheDocument();

    fireEvent.click(getByRole('button', { name: 'Retry' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it('takes the test id of the picker it replaces, so one screen can hold more than one', () => {
    const { getByTestId, queryByTestId } = renderWithTheme(
      <ToolListError
        onRetry={vi.fn()}
        testId="loop-tool-list-error"
      />,
    );

    expect(getByTestId('loop-tool-list-error')).toBeInTheDocument();
    expect(queryByTestId('tool-list-error')).not.toBeInTheDocument();
  });

  it('takes a caller message for a read that is not a tool list', () => {
    const { getByText, queryByText } = renderWithTheme(
      <ToolListError
        onRetry={vi.fn()}
        message="The tool settings did not load. Try again."
      />,
    );

    expect(getByText('The tool settings did not load. Try again.')).toBeInTheDocument();
    expect(queryByText('The tool list did not load. Try again.')).not.toBeInTheDocument();
  });

  it('says tool discovery is turned off, with no retry, when the deployment disabled it', () => {
    const { getByTestId, getByText, queryByRole, queryByText } = renderWithTheme(
      <ToolListError
        onRetry={vi.fn()}
        discoveryDisabled
      />,
    );

    expect(getByTestId('tool-list-error')).toBeInTheDocument();
    expect(getByText('Tool discovery is turned off on this deployment. Ask an administrator to enable it.')).toBeInTheDocument();
    expect(queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument();
    expect(queryByText('The tool list did not load. Try again.')).not.toBeInTheDocument();
  });
});
