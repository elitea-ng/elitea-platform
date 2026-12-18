/**
 * One provider run's answer, from its TWO copies (issue #3975).
 *
 * A provider tool that writes an answer (Inventory's `investigate`, DeepWiki's
 * `ask`) sends every fragment twice: into the invocation's read-once
 * `custom_events`, which the 1 s poll drains, and down the token stream, which
 * the project event stream carries to the invoking user as it is written. Both
 * copies are the same fragments in the same order, so each is a PREFIX of the
 * answer, and the answer shown is simply the longer of the two:
 *
 * - while the stream is live it is ahead, and the poll's copy adds nothing;
 * - when the stream is unavailable, cut short or loses a frame, the poll's
 *   copy catches up from where the stream stopped, so no text is lost and none
 *   is shown twice.
 *
 * A stream frame is numbered (`seq`, from 0). A frame out of order means one
 * was lost (the stream is at-most-once): the stream is then ignored for the
 * rest of the run rather than shown with a hole in it.
 *
 * Lengths are counted in UTF-16 code units on both sides, which is what both
 * copies are made of; neither copy is ever split.
 */

/** The text each source adds to what is already shown. */
interface AnswerMerge {
  /** One fragment from the poll: the text it adds, '' when the stream already showed it. */
  readonly fromPoll: (fragment: string) => string;
  /** One frame from the token stream: the text it adds, '' when already shown or the stream was given up. */
  readonly fromStream: (seq: number, text: string) => string;
  /** Stop taking the stream (the run was stopped): the poll alone finishes the answer. */
  readonly closeStream: () => void;
}

/** A merge for one run. Make a new one for every question. */
export function createAnswerMerge(): AnswerMerge {
  let shown = 0;
  let polled = 0;
  let streamed = 0;
  let nextSeq = 0;
  let streamOpen = true;

  // `total` is the length of one source's copy once `text` is appended. That
  // copy was at most `shown` long before, so what it adds is its last
  // `total - shown` characters, never more than `text` itself.
  const advance = (total: number, text: string): string => {
    if (total <= shown) return '';
    const added = text.slice(text.length - (total - shown));
    shown = total;
    return added;
  };

  return {
    fromPoll: (fragment) => {
      polled += fragment.length;
      return advance(polled, fragment);
    },
    fromStream: (seq, text) => {
      if (!streamOpen) return '';
      if (seq !== nextSeq) {
        streamOpen = false;
        return '';
      }
      nextSeq += 1;
      streamed += text.length;
      return advance(streamed, text);
    },
    closeStream: () => {
      streamOpen = false;
    },
  };
}

/** The structured event a poll's answer fragment travels in (provider SPI, issue #701). */
const TOKEN_EVENT = 'llm_chunk';

/**
 * The answer fragment a drained `custom_events` message carries, or null for a
 * progress line. The envelope is `{"event":"llm_chunk","data":{"text":…}}`,
 * as a JSON string or already parsed.
 */
export function answerFragment(message: unknown): string | null {
  let value: unknown = message;
  if (typeof message === 'string') {
    if (!message.startsWith('{')) return null;
    try {
      value = JSON.parse(message);
    } catch {
      return null;
    }
  }
  if (typeof value !== 'object' || value === null) return null;
  const { event, data } = value as { event?: unknown; data?: unknown };
  if (event !== TOKEN_EVENT || typeof data !== 'object' || data === null) return null;
  const { text } = data as { text?: unknown };
  return typeof text === 'string' && text !== '' ? text : null;
}
