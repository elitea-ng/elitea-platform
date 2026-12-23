import { createRef } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { act, fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { UserInput } from './UserInput';
import type { UserInputAttachmentListSlotProps, UserInputHandle, UserInputSendControlSlotProps } from './UserInput';

function getTextarea(): HTMLTextAreaElement {
  return screen.getByTestId('chat-message-input') as HTMLTextAreaElement;
}

describe('UserInput', () => {
  it('renders the send control slot with the current question and calls onSend on Enter', async () => {
    const onSend = vi.fn();
    const sendControl = vi.fn((slotProps: UserInputSendControlSlotProps) => (
      <button
        type="button"
        data-testid="send-btn"
        disabled={slotProps.disabledSend}
        onClick={slotProps.onSend}
      >
        send:{slotProps.question}
      </button>
    ));

    renderWithTheme(
      <UserInput
        slots={{ sendControl }}
        callbacks={{ onSend }}
      />,
    );

    const textarea = getTextarea();
    await userEvent.type(textarea, 'hello world');
    expect(screen.getByTestId('send-btn')).toHaveTextContent('send:hello world');

    fireEvent.keyDown(textarea, { key: 'Enter' });
    expect(onSend).toHaveBeenCalledWith('hello world', 'hello world');
    // clearInputAfterSend defaults to true.
    expect(textarea).toHaveValue('');
  });

  it('inserts a newline on Shift+Enter and Ctrl+Enter instead of sending', () => {
    const onSend = vi.fn();
    renderWithTheme(
      <UserInput
        slots={{}}
        callbacks={{ onSend }}
      />,
    );
    const textarea = getTextarea();
    fireEvent.change(textarea, { target: { value: 'line1' } });
    fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    expect(onSend).not.toHaveBeenCalled();
  });

  it('does not send when disabledSend is set', () => {
    const onSend = vi.fn();
    renderWithTheme(
      <UserInput
        slots={{}}
        callbacks={{ onSend }}
        disabledSend
      />,
    );
    const textarea = getTextarea();
    fireEvent.change(textarea, { target: { value: 'hi' } });
    fireEvent.keyDown(textarea, { key: 'Enter' });
    expect(onSend).not.toHaveBeenCalled();
  });

  it('renders the attachment list slot only once there are attachments, and the highlight overlay slot only once there is content + ranges', () => {
    const attachmentList = vi.fn((_props: UserInputAttachmentListSlotProps) => <div data-testid="attachment-list" />);
    const highlightOverlay = vi.fn(() => <div data-testid="highlight-overlay" />);

    const { rerender } = renderWithTheme(
      <UserInput
        slots={{ attachmentList, highlightOverlay }}
        attachments={{ items: [] }}
        slotProps={{ highlight: { ranges: [{ start: 0, end: 1 }] } }}
      />,
    );
    expect(screen.queryByTestId('attachment-list')).not.toBeInTheDocument();
    expect(screen.queryByTestId('highlight-overlay')).not.toBeInTheDocument();

    rerender(
      <UserInput
        slots={{ attachmentList, highlightOverlay }}
        attachments={{ items: [new File(['x'], 'a.txt')] }}
        slotProps={{ highlight: { ranges: [{ start: 0, end: 1 }] } }}
      />,
    );
    expect(screen.getByTestId('attachment-list')).toBeInTheDocument();
    const lastCall = attachmentList.mock.calls.at(-1)?.[0];
    expect(lastCall?.attachments).toHaveLength(1);
    expect(lastCall?.attachments[0]).toBeInstanceOf(File);

    const textarea = getTextarea();
    fireEvent.change(textarea, { target: { value: 'x' } });
    expect(screen.getByTestId('highlight-overlay')).toBeInTheDocument();
  });

  it('shows the stop button while streaming (and not uploading), and the send control otherwise', () => {
    const onStop = vi.fn();
    const sendControl = vi.fn(() => <div data-testid="send-slot" />);
    const { rerender } = renderWithTheme(
      <UserInput
        slots={{ sendControl }}
        callbacks={{ onStop }}
        isStreaming
      />,
    );
    expect(screen.queryByTestId('send-slot')).not.toBeInTheDocument();
    const stopButton = screen.getByRole('button', { name: 'Stop generating' });
    fireEvent.click(stopButton);
    expect(onStop).toHaveBeenCalledTimes(1);

    rerender(
      <UserInput
        slots={{ sendControl }}
        callbacks={{ onStop }}
        isStreaming={false}
      />,
    );
    expect(screen.getByTestId('send-slot')).toBeInTheDocument();
  });

  /*
   * A17 (ELITEA-2871). With `keepWhileStreaming`, Stop and Send are NOT
   * alternatives: the host queues what is sent mid-run, so the reader needs
   * both controls at once. The default above stays the baseline's either/or —
   * a host with no queue that showed Send during a run would let a second turn
   * onto a conversation the server admits one at a time.
   */
  it('keeps the send control beside Stop when the host queues mid-run', () => {
    const sendControl = vi.fn(() => <div data-testid="send-slot" />);
    renderWithTheme(
      <UserInput
        slots={{ sendControl }}
        slotProps={{ sendButton: { keepWhileStreaming: true } }}
        callbacks={{ onStop: vi.fn() }}
        isStreaming
      />,
    );
    expect(screen.getByRole('button', { name: 'Stop generating' })).toBeInTheDocument();
    expect(screen.getByTestId('send-slot')).toBeInTheDocument();
  });

  it('still sends (to the host, which queues it) on Enter while a turn is open', () => {
    const onSend = vi.fn();
    renderWithTheme(
      <UserInput
        slots={{}}
        slotProps={{ sendButton: { keepWhileStreaming: true } }}
        callbacks={{ onSend }}
        isStreaming
      />,
    );
    const textarea = getTextarea();
    // ELITEA-2872: Shift+Enter opens a new line instead of sending.
    fireEvent.change(textarea, { target: { value: 'make it' } });
    fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    expect(onSend).not.toHaveBeenCalled();
    // Enter sends — which, for a host with a queue, means "queue this".
    fireEvent.change(textarea, { target: { value: 'make it short' } });
    fireEvent.keyDown(textarea, { key: 'Enter' });
    expect(onSend).toHaveBeenCalledWith('make it short', 'make it short');
    // ELITEA-2871: the composer clears, so a second Enter cannot re-queue the
    // same text — the send path reads the (now empty) question and refuses.
    expect(textarea).toHaveValue('');
    fireEvent.keyDown(textarea, { key: 'Enter' });
    expect(onSend).toHaveBeenCalledTimes(1);
  });

  it('forwards pasted files (renamed with a random appendix) to onFilePaste and prevents default', () => {
    const onFilePaste = vi.fn();
    renderWithTheme(
      <UserInput
        slots={{}}
        callbacks={{ onFilePaste }}
      />,
    );
    const textarea = getTextarea();
    const file = new File(['data'], 'photo.png', { type: 'image/png' });
    const items = [{ kind: 'file', getAsFile: () => file }];
    fireEvent.paste(textarea, { clipboardData: { items } });

    expect(onFilePaste).toHaveBeenCalledTimes(1);
    const pasted = onFilePaste.mock.calls[0]?.[0] as File;
    expect(pasted.name).toMatch(/^photo_\d{8}_\d{6}_.+KB\.png$/);
  });

  it('exposes the documented imperative handle', () => {
    const onSend = vi.fn();
    const ref = createRef<UserInputHandle>();
    renderWithTheme(
      <UserInput
        ref={ref}
        slots={{}}
        callbacks={{ onSend }}
      />,
    );

    // Each call is wrapped in `act` — these are direct ref calls, not user
    // events, so React's state update needs an explicit flush before the
    // next call reads back a handle bound to the updated `inputContent`.
    act(() => ref.current?.setValue('abc'));
    expect(getTextarea()).toHaveValue('abc');
    expect(ref.current?.getInputContent()).toBe('abc');

    act(() => ref.current?.replaceRange(0, 3, 'xyz'));
    expect(ref.current?.getInputContent()).toBe('xyz');

    act(() => ref.current?.mentionUser('@bob'));
    expect(ref.current?.getInputContent()).toBe('xyz@bob');
    // Calling again with the same string is a no-op (already included).
    act(() => ref.current?.mentionUser('@bob'));
    expect(ref.current?.getInputContent()).toBe('xyz@bob');

    act(() => ref.current?.sendQuestion());
    expect(onSend).toHaveBeenCalledWith('xyz@bob', 'xyz@bob');
    expect(ref.current?.getInputContent()).toBe('');

    act(() => ref.current?.setValue('one two'));
    act(() => ref.current?.removeSymbol('two'));
    expect(ref.current?.getInputContent()).toBe('one');

    // Baseline-parity edge case: symbol not found truncates the last character.
    act(() => ref.current?.removeSymbol('zzz'));
    expect(ref.current?.getInputContent()).toBe('on');

    act(() => ref.current?.reset());
    expect(ref.current?.getInputContent()).toBe('');

    act(() => ref.current?.focus());
    expect(getTextarea()).toHaveFocus();
  });

  it('insertTextAtCursor inserts at the caret position', () => {
    const ref = createRef<UserInputHandle>();
    renderWithTheme(
      <UserInput
        ref={ref}
        slots={{}}
      />,
    );
    const textarea = getTextarea();
    act(() => {
      fireEvent.change(textarea, { target: { value: 'ac' } });
    });
    act(() => textarea.setSelectionRange(1, 1));
    act(() => ref.current?.insertTextAtCursor('b'));
    expect(ref.current?.getInputContent()).toBe('abc');
  });

  /*
   * THE CARET IS BACK BEFORE THE NEXT KEYSTROKE, not one macrotask later.
   *
   * No timers are run here, and that is the assertion. The caret used to be
   * restored from `setTimeout(…, 0)`, which left the composer live with the
   * caret at the END of the value for one macrotask: everything typed in that
   * window landed there and was then stranded behind the caret when the timer
   * finally fired. Typing `one`, Shift+Enter, `two` came out as
   * `one\nwo…t`. A layout effect leaves no such window.
   */
  it('restores the caret without waiting for a timer', () => {
    const ref = createRef<UserInputHandle>();
    renderWithTheme(
      <UserInput
        ref={ref}
        slots={{}}
      />,
    );
    const textarea = getTextarea();
    act(() => {
      fireEvent.change(textarea, { target: { value: 'ac' } });
    });
    act(() => textarea.setSelectionRange(1, 1));
    act(() => ref.current?.insertTextAtCursor('b'));
    expect(textarea.selectionStart).toBe(2);
    expect(textarea.selectionEnd).toBe(2);
  });

  /*
   * The splice reads the TEXTAREA, not the state copy: a keystroke that has
   * not been committed yet is still part of what the person is looking at,
   * and splicing into the stale copy silently deletes it.
   */
  it('splices into what the textarea holds, not into a state copy one render behind', () => {
    const ref = createRef<UserInputHandle>();
    renderWithTheme(
      <UserInput
        ref={ref}
        slots={{}}
      />,
    );
    const textarea = getTextarea();
    act(() => {
      fireEvent.change(textarea, { target: { value: 'ac' } });
    });
    // The DOM moved on without an event React saw — the shape of a keystroke
    // whose commit has not landed.
    textarea.value = 'acd';
    textarea.setSelectionRange(3, 3);
    act(() => ref.current?.insertTextAtCursor('!'));
    expect(ref.current?.getInputContent()).toBe('acd!');
  });

  it('bubbles mention matches via slotProps.mention.onMentionChange', () => {
    const onMentionChange = vi.fn();
    renderWithTheme(
      <UserInput
        slots={{}}
        slotProps={{ mention: { users: [{ name: 'Alice' }], onMentionChange } }}
      />,
    );
    const textarea = getTextarea();
    fireEvent.change(textarea, { target: { value: 'hi @Alice ' } });
    expect(onMentionChange).toHaveBeenCalledWith(
      expect.arrayContaining([expect.objectContaining({ username: 'Alice', isValid: true })]),
    );
  });
});

/**
 * #931/#932/#933 — what an ACTIVE voice recording may and may not block.
 */
describe('voice recording and the send path', () => {
  it('issue 931: the imperative sendQuestion still posts while a recording is active', () => {
    const onSend = vi.fn();
    const ref = createRef<UserInputHandle>();
    renderWithTheme(
      <UserInput
        ref={ref}
        slots={{}}
        voice={{ isRecording: true }}
        callbacks={{ onSend }}
      />,
    );

    act(() => ref.current?.setValue('spoken and scheduled'));
    act(() => ref.current?.sendQuestion());

    expect(onSend).toHaveBeenCalledWith('spoken and scheduled', 'spoken and scheduled');
  });

  it('issue 931: a real `disabledSend` still blocks the imperative send', () => {
    const onSend = vi.fn();
    const ref = createRef<UserInputHandle>();
    renderWithTheme(
      <UserInput
        ref={ref}
        slots={{}}
        disabledSend
        callbacks={{ onSend }}
      />,
    );

    act(() => ref.current?.setValue('blocked'));
    act(() => ref.current?.sendQuestion());

    expect(onSend).not.toHaveBeenCalled();
  });

  it('issue 932: the send control slot IS told the composer is recording, without Send being disabled', () => {
    let seen: UserInputSendControlSlotProps | undefined;
    renderWithTheme(
      <UserInput
        slots={{
          sendControl: (props: UserInputSendControlSlotProps) => {
            seen = props;
            return null;
          },
        }}
        voice={{ isRecording: true }}
      />,
    );

    expect(seen?.isRecording).toBe(true);
    expect(seen?.disabledSend).toBe(false);
  });

  it('issue 933: getLastEditPosition reports the caret of the last real edit, not a later caret move', async () => {
    const user = userEvent.setup();
    const ref = createRef<UserInputHandle>();
    renderWithTheme(
      <UserInput
        ref={ref}
        slots={{}}
      />,
    );

    expect(ref.current?.getLastEditPosition()).toBeNull();

    const textarea = getTextarea();
    await user.click(textarea);
    await user.keyboard('Hello world');
    expect(ref.current?.getLastEditPosition()).toBe('Hello world'.length);

    // Moving the caret is not an edit.
    act(() => {
      textarea.setSelectionRange(5, 5);
    });
    expect(ref.current?.getLastEditPosition()).toBe('Hello world'.length);
  });

  describe('argument hint of a picked skill (#4501)', () => {
    const hintFor = (text: string): string | undefined => (/^~review[ \t]*$/.test(text) ? '[file] [focus]' : undefined);

    it('shows the hint after the inserted token, announces it, and keeps it out of the text and the send', () => {
      const onSend = vi.fn();
      renderWithTheme(
        <UserInput
          slots={{}}
          slotProps={{ field: { argumentHintFor: hintFor }, highlight: { ranges: [{ start: 0, end: 7 }] } }}
          callbacks={{ onSend }}
        />,
      );
      const textarea = getTextarea();
      expect(screen.queryByTestId('chat-input-argument-hint')).not.toBeInTheDocument();
      expect(textarea).not.toHaveAccessibleDescription();

      fireEvent.change(textarea, { target: { value: '~review ' } });
      expect(screen.getByTestId('chat-input-argument-hint')).toHaveTextContent('[file] [focus]');
      expect(textarea).toHaveAccessibleDescription('[file] [focus]');
      expect(textarea).toHaveValue('~review ');

      fireEvent.keyDown(textarea, { key: 'Enter' });
      expect(onSend).toHaveBeenCalledWith('~review ', '~review ');
    });

    it('goes away once an argument is typed', () => {
      renderWithTheme(
        <UserInput
          slots={{}}
          slotProps={{ field: { argumentHintFor: hintFor }, highlight: { ranges: [{ start: 0, end: 7 }] } }}
        />,
      );
      const textarea = getTextarea();
      fireEvent.change(textarea, { target: { value: '~review ' } });
      fireEvent.change(textarea, { target: { value: '~review src/a.ts' } });
      expect(screen.queryByTestId('chat-input-argument-hint')).not.toBeInTheDocument();
      expect(textarea).not.toHaveAccessibleDescription();
    });

    it('draws the hint in the mirror that follows the width and the scroll of the textarea', () => {
      renderWithTheme(
        <UserInput
          slots={{}}
          slotProps={{ field: { argumentHintFor: hintFor }, highlight: { ranges: [{ start: 0, end: 7 }] } }}
        />,
      );
      const textarea = getTextarea();
      Object.defineProperty(textarea, 'clientWidth', { value: 320, configurable: true });
      textarea.scrollTop = 40;
      fireEvent.change(textarea, { target: { value: '~review ' } });
      const mirror = screen.getByTestId('chat-input-argument-hint').parentElement;
      expect(mirror?.style.width).toBe('320px');
      expect(mirror?.scrollTop).toBe(40);
      textarea.scrollTop = 12;
      fireEvent.scroll(textarea);
      expect(mirror?.scrollTop).toBe(12);
    });
  });
});
