/**
 * Keeps a scrolling transcript on its newest line while it grows — as long
 * as the person is at the bottom. Scrolling up to read stops the follow;
 * scrolling back down resumes it. A reopened thread starts at its end.
 * `following` tells the transcript what it may unmount above the reader.
 */
import { useEffect, useRef, useState } from 'react';

/** How close to the end still counts as "at the bottom", in px. */
const SLACK_PX = 48;

export function useStickToBottom<S extends HTMLElement, C extends HTMLElement>(): { scrollRef: React.RefObject<S | null>; contentRef: React.RefObject<C | null>; following: boolean } {
  const scrollRef = useRef<S>(null);
  const contentRef = useRef<C>(null);
  const follows = useRef(true);
  const [following, setFollowing] = useState(true);

  useEffect(() => {
    const scroller = scrollRef.current;
    const content = contentRef.current;
    if (scroller === null || content === null || typeof ResizeObserver === 'undefined') return undefined;
    const onScroll = (): void => {
      follows.current = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= SLACK_PX;
      setFollowing(follows.current);
    };
    const observer = new ResizeObserver(() => {
      if (follows.current) scroller.scrollTop = scroller.scrollHeight;
    });
    scroller.addEventListener('scroll', onScroll, { passive: true });
    observer.observe(content);
    return () => {
      scroller.removeEventListener('scroll', onScroll);
      observer.disconnect();
    };
  }, []);

  return { scrollRef, contentRef, following };
}
