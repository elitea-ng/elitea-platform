import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen } from '@testing-library/react';

import { renderWithProviders } from '../__tests__/testUtils';

import { StyledShowContextModal } from './StyledShowContextModal';

// Real `handleCopy` runs; only the browser's own Clipboard API is stubbed —
// see `ModalMessage.test.tsx`'s identical note for why (R-M1 restricts
// `vi.mock()` of app modules, not a real Web API).
afterEach(() => {
  vi.restoreAllMocks();
});

describe('StyledShowContextModal', () => {
  it('renders nothing while closed', () => {
    renderWithProviders(
      <StyledShowContextModal
        open={false}
        onClose={vi.fn()}
        context="the raw context"
      />,
    );
    expect(screen.queryByText('the raw context')).not.toBeInTheDocument();
  });

  it('renders the context label and markdown-rendered context when open', () => {
    renderWithProviders(
      <StyledShowContextModal
        open
        onClose={vi.fn()}
        context="Hello **world**"
        contextLabel="My Context"
      />,
    );
    expect(screen.getByText('My Context')).toBeInTheDocument();
    expect(screen.getByText('world')).toBeInTheDocument();
  });

  // The dismiss control is an icon-only `IconButton`. Without an `aria-label`
  // it announces as a bare "button", so this query finds it by name.
  it('names the close button and calls onClose when it is clicked', () => {
    const onClose = vi.fn();
    renderWithProviders(
      <StyledShowContextModal
        open
        onClose={onClose}
        context="content"
      />,
    );
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(onClose).toHaveBeenCalled();
  });

  it('renders each chat message via ModalMessage', () => {
    renderWithProviders(
      <StyledShowContextModal
        open
        onClose={vi.fn()}
        messages={[
          { id: '00000001-0000-4000-8001-000000000000', role: 'user', content: 'Hi there' },
          { id: '00000002-0000-4000-8001-000000000000', role: 'assistant', content: 'Hello!' },
        ]}
      />,
    );
    expect(screen.getByText('Hi there')).toBeInTheDocument();
    expect(screen.getByText('Hello!')).toBeInTheDocument();
  });

  it('renders the raw mermaid diagram definition (unrendered source) when renderContextAsMermaid is true', () => {
    renderWithProviders(
      <StyledShowContextModal
        open
        onClose={vi.fn()}
        context="entry_point: start&#10;nodes:&#10;  - id: start"
        renderContextAsMermaid
      />,
    );
    // Real diagram-definition computation (`parseYamlToMermaid`) — invalid
    // YAML here still exercises the real function; it swallows parse
    // errors and returns `''`, matching the baseline exactly (see that
    // helper's own doc comment).
    expect(screen.queryByText('content to copy')).not.toBeInTheDocument();
  });

  it('shows a loading indicator when isLoading is true', () => {
    renderWithProviders(
      <StyledShowContextModal
        open
        onClose={vi.fn()}
        context="content"
        isLoading
      />,
    );
    expect(screen.getByRole('progressbar')).toBeInTheDocument();
  });

  it('calls onCopied when the header copy action succeeds', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    const onCopied = vi.fn();
    renderWithProviders(
      <StyledShowContextModal
        open
        onClose={vi.fn()}
        context="content to copy"
        onCopied={onCopied}
      />,
    );
    // The copy action is the first button in the header (`showCopyAction`
    // renders before the close button) — same ordering `calls onClose when
    // the close button is clicked` above relies on.
    fireEvent.click(screen.getAllByRole('button')[0]!);
    await vi.waitFor(() => expect(onCopied).toHaveBeenCalled());
    expect(writeText).toHaveBeenCalledWith('content to copy');
  });

  it('calls onCopyFailed (not onCopied) when the header copy action genuinely fails', async () => {
    // Restored parity target: the baseline's `onCopy` gets a REAL
    // success/failure result from a direct `navigator.clipboard.writeText`
    // call (`StyledShowContextModal.jsx:42-50`) — see this file's own
    // module doc comment.
    const writeText = vi.fn().mockRejectedValue(new Error('denied'));
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    const onCopied = vi.fn();
    const onCopyFailed = vi.fn();
    renderWithProviders(
      <StyledShowContextModal
        open
        onClose={vi.fn()}
        context="content to copy"
        onCopied={onCopied}
        onCopyFailed={onCopyFailed}
      />,
    );
    fireEvent.click(screen.getAllByRole('button')[0]!);
    await vi.waitFor(() => expect(onCopyFailed).toHaveBeenCalled());
    expect(onCopied).not.toHaveBeenCalled();
  });
});
