import { useEffect, useRef, useState } from 'react';

/** One step of the reveal. The answer is parsed as Markdown on each step, so not on every frame. */
export const REVEAL_STEP_MS = 50;
/** Text that waits is on screen after about this long, however much arrived at once. */
export const REVEAL_CATCH_UP_MS = 600;
/** The slowest reveal, in characters per step (about 60 characters per second). */
const MIN_STEP = 3;
/** How far a step may go on to end at a word. */
const WORD_REACH = 12;

/**
 * How much of `text` to show after one more step from `shown`: a share of what waits, so a slow
 * stream reads as typing and a big block still catches up, rounded up to the end of a word.
 */
export function nextReveal(shown: number, text: string): number {
  const waiting = text.length - shown;
  if (waiting <= 0) return text.length;
  let end = shown + Math.max(MIN_STEP, Math.ceil((waiting * REVEAL_STEP_MS) / REVEAL_CATCH_UP_MS));
  if (end >= text.length) return text.length;
  const space = text.slice(end, end + WORD_REACH).search(/\s/);
  if (space >= 0) end += space;
  // Never between the two halves of one character (an emoji).
  const code = text.charCodeAt(end - 1);
  return code >= 0xd800 && code <= 0xdbff ? end + 1 : end;
}

/**
 * The part of a growing answer that is on screen. The steps run on their own clock: new text never
 * restarts it, so an answer that arrives without a gap keeps moving. `enabled` false (the answer
 * is complete) shows all of it. `gradual` false (Reduce Motion) shows what arrived at each step.
 */
export function useSmoothText(value: string, { enabled, gradual, stepMs = REVEAL_STEP_MS }: { enabled: boolean; gradual: boolean; stepMs?: number }): string {
  const [shown, setShown] = useState(value);
  const latest = useRef(value);
  useEffect(() => {
    latest.current = value;
  }, [value]);
  useEffect(() => {
    if (!enabled) return;
    const timer = setInterval(() => {
      setShown((before) => {
        const text = latest.current;
        if (before === text) return before;
        // A replaced text (not a longer one) shows as it is.
        if (!gradual || !text.startsWith(before)) return text;
        return text.slice(0, nextReveal(before.length, text));
      });
    }, stepMs);
    return () => clearInterval(timer);
  }, [enabled, gradual, stepMs]);
  return enabled ? shown : value;
}
