import { useEffect, useRef, useState } from 'react';

/** One step of the reveal, about 30 per second. */
export const REVEAL_STEP_MS = 33;
/** How long a word takes to fade in. */
export const FADE_MS = 420;
/** Text that waits is on screen after about this long, however much arrived at once. */
const CATCH_UP_MS = 550;
/** The same once the answer is complete: the rest flows out quickly. */
const DRAIN_MS = 180;
/** The slowest reveal, in characters per millisecond. */
const MIN_SPEED = 0.045;
/** How fast the speed follows the stream (0–1 per step): a burst speeds the text up, it does not jump. */
const EASE = 0.18;
/** The end of the text may be half a word: it waits for its rest this long. */
const HALF_WORD_MS = 250;
/** The most characters the reveal saves up while a word is held. */
const MAX_CREDIT = 32;
/** An answer already longer than this when its row appears (a chat opened again) shows at once. */
const REPLAY_LIMIT = 240;
/** A word with the space before it; a very long one (a URL, a language without spaces) in parts. */
const WORD = /\s*\S{1,24}/uy;

export interface Reveal {
  text: string;
  /** The clock of the last step (the fade reads it); infinite: nothing fades. */
  now: number;
  /** Characters per millisecond. */
  speed: number;
  /** Characters the reveal has earned and not shown (a word shows whole). */
  credit: number;
  changedAt: number;
  /** The length of the arrived text and when it last grew. */
  arrived: number;
  grewAt: number;
}

export function firstReveal(value: string, gradual: boolean): Reveal {
  const text = gradual && value.length <= REPLAY_LIMIT ? '' : value;
  return { text, now: Infinity, speed: MIN_SPEED, credit: 0, changedAt: 0, arrived: 0, grewAt: 0 };
}

/** One step: whole words, at a speed that follows how much text waits. The same object when nothing moves. */
export function nextReveal(before: Reveal, value: string, now: number, done: boolean): Reveal {
  // A replaced text (not a longer one) shows as it is.
  if (!value.startsWith(before.text)) return { ...firstReveal(value, false), now, changedAt: now, arrived: value.length, grewAt: now };
  const waiting = value.length - before.text.length;
  if (waiting === 0 && Number.isFinite(before.now) && now - before.changedAt > FADE_MS) return before;
  const elapsed = Number.isFinite(before.now) ? Math.min(Math.max(now - before.now, 0), 100) : REVEAL_STEP_MS;
  const wanted = Math.max(MIN_SPEED, waiting / (done ? DRAIN_MS : CATCH_UP_MS));
  const speed = done ? Math.max(before.speed, wanted) : before.speed + (wanted - before.speed) * EASE;
  const grewAt = value.length === before.arrived ? before.grewAt : now;
  let credit = before.credit + speed * elapsed;
  let end = before.text.length;
  while (end < value.length) {
    WORD.lastIndex = end;
    const word = WORD.exec(value)?.[0];
    // A word longer than the most that is saved up shows with what there is.
    if (word === undefined || (word.length > credit && credit < MAX_CREDIT)) break;
    if (end + word.length === value.length && !done && now - grewAt < HALF_WORD_MS) break;
    end += word.length;
    credit = Math.max(credit - word.length, 0);
  }
  const moved = end > before.text.length;
  return {
    text: moved ? value.slice(0, end) : before.text,
    now,
    speed,
    // What a held word cannot use is not saved up for a burst.
    credit: Math.min(credit, MAX_CREDIT),
    changedAt: moved ? now : before.changedAt,
    arrived: value.length,
    grewAt,
  };
}

/**
 * The part of a growing answer that is on screen, and the clock its words fade in by. The steps
 * run on their own clock, so text that arrives in blocks still flows; a finished answer flows out
 * to its end. `gradual` false (Reduce Motion): the text as it arrives, no fade.
 */
export function useSmoothText(value: string, { streaming, gradual }: { streaming: boolean; gradual: boolean }): { text: string; now: number } {
  const [reveal, setReveal] = useState(() => firstReveal(value, gradual));
  const latest = useRef({ value, done: !streaming });
  useEffect(() => {
    latest.current = { value, done: !streaming };
  }, [value, streaming]);
  const running = gradual && (streaming || value.trimEnd() !== reveal.text.trimEnd() || reveal.now - reveal.changedAt <= FADE_MS);
  useEffect(() => {
    if (!running) return;
    const timer = setInterval(() => {
      const now = Date.now();
      setReveal((before) => nextReveal(before, latest.current.value, now, latest.current.done));
    }, REVEAL_STEP_MS);
    return () => clearInterval(timer);
  }, [running]);
  return gradual ? { text: reveal.text, now: reveal.now } : { text: value, now: Infinity };
}
