/**
 * The live feed of the signal list (ADR-0058 section 4, E5.12, issue 2414):
 *
 *   GET /console/security_signals/stream   text/event-stream
 *                                        security.signals.view, or
 *                                        security.signals.project.view in a project
 *
 * The server sends one `security_signal.recorded` frame per new signal that
 * the caller may see: its id, its project (null for the platform), its type
 * and its severity, never content. A frame does not become a row by itself:
 * it counts towards the "new signals" bar, and showing them reads the list
 * again through the read routes, which check scope again. Only the
 * administration console's list follows the feed: a project view calls the
 * project routes only and never opens this stream. The list counts only the
 * frames its applied filters would list, as far as a frame tells:
 * its project, type and severity, and the end of the date range
 * (`frameMatchesFilters`). The count starts again whenever the list is read.
 *
 * The tab holds one connection, shared by every list (`useSharedEventSource`).
 * Delivery is at most once, so the list is also read again when the stream
 * comes back after a drop. The list never changes under the reader while the
 * stream is up; only a stream that failed for good (no permission, the
 * live-update plane off) leaves a timer that reads the list again.
 *
 * A stream can also stay open and carry nothing: the server's feed cannot
 * publish (for example the live-update server refuses its subject) or its
 * connection is down. The server then sends a `security_signal.degraded`
 * frame when the stream opens and on every heartbeat (issue 3760). While
 * those arrive, or until a signal frame does, the same timer reads the list
 * and the hook reports `degraded` so the list says so.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import { getListSecuritySignalsQueryKey } from '@/shared/api/generated/admin/admin';
import { SecuritySignalStreamDegraded } from '@/shared/api/generated/model/securitySignalStreamDegraded.zod';
import { SecuritySignalStreamFrame, type SecuritySignalStreamFrameOutput } from '@/shared/api/generated/model/securitySignalStreamFrame.zod';
import { useSharedEventSource } from '@/shared/api/sse';
import { getConfig } from '@/shared/config';

import type { SecuritySignalFilters } from './securitySignalListApi';
import { parseObjectId, sameId } from '@elitea/client-core/ids';

/** The SSE event name of a frame. */
const SECURITY_SIGNAL_STREAM_EVENT = 'security_signal.recorded';

/** The SSE event name of a degraded report: the stream is open but cannot be trusted to carry a signal. */
const SECURITY_SIGNAL_DEGRADED_EVENT = 'security_signal.degraded';

/** How often the list is read again while the stream is closed for good or degraded. */
const SECURITY_SIGNAL_LIVE_REFRESH_MS = 120_000;

/**
 * How long a degraded report holds without another: the server repeats it on
 * every 30 second heartbeat, so three missed beats mean the report ended (the
 * feed works again, or the stream was replaced by one that does not repeat it).
 */
const SECURITY_SIGNAL_DEGRADED_HOLD_MS = 90_000;

/** A frame (the generated `SecuritySignalStreamFrame` schema), or null for anything that is not one. */
function parseSecuritySignalFrame(data: string): SecuritySignalStreamFrameOutput | null {
  let raw: unknown;
  try {
    raw = JSON.parse(data);
  } catch {
    return null;
  }
  const parsed = SecuritySignalStreamFrame.safeParse(raw);
  return parsed.success ? parsed.data : null;
}

function useStreamUrl(): string | null {
  const config = getConfig();
  const serverUrl = config.status === 'ok' ? config.config.vite_server_url : null;
  return useMemo(() => (serverUrl ? `${serverUrl}/console/security_signals/stream` : null), [serverUrl]);
}

/** The start of the calendar day after `day` (`yyyy-mm-dd`), in the viewer's time zone. */
function dayAfter(day: string): Date {
  const [year = 0, month = 1, date = 1] = day.split('-').map(Number);
  const at = new Date(2000, 0, 1);
  at.setFullYear(year, month - 1, date + 1);
  return at;
}

/**
 * Whether the list read under `filters` would hold the frame's signal, as far
 * as the frame tells: its project (a central list's project filter; `0` is
 * the platform), its type, its severity, and the end of the date range (a
 * signal recorded now is past a range that ended). Filters the frame cannot
 * answer (category, confidence, agent, actor role, triage, the range's start)
 * count the frame.
 */
export function frameMatchesFilters(
  frame: SecuritySignalStreamFrameOutput,
  filters: SecuritySignalFilters | undefined,
  central: boolean,
  now: Date = new Date(),
): boolean {
  if (filters === undefined) return true;
  const type = filters.type.trim();
  if (type !== '' && frame.type !== type) return false;
  if (filters.severity !== '' && frame.severity !== filters.severity) return false;
  if (filters.to !== '' && dayAfter(filters.to) <= now) return false;
  return !central || projectMatches(frame, filters.project.trim(), filters.platform !== '');
}

/**
 * Whether a central list's project filter holds the frame: the project typed, and the platform partition when it is
 * included (alone, when no project is typed). Empty or not an id, and no platform: any.
 */
function projectMatches(frame: SecuritySignalStreamFrameOutput, project: string, includePlatform: boolean): boolean {
  const id = parseObjectId(project);
  if (id === null) return !includePlatform || frame.project_id === null;
  return sameId(frame.project_id, id) || (includePlatform && frame.project_id === null);
}

interface SecuritySignalLiveOptions {
  /** The filters the list was read under. */
  readonly filters?: SecuritySignalFilters | undefined;
  /** When the list was last read (`dataUpdatedAt`): the count starts again. */
  readonly readAt?: number | undefined;
}

interface SecuritySignalLive {
  /** The stream is open but the server says it cannot carry new signals: the list reads on a timer. */
  readonly degraded: boolean;
  /** How many new signals arrived since the list was last read. */
  readonly fresh: number;
  /** Reads the list again, which shows them. */
  readonly showNew: () => void;
}

/** Follow the live feed while the administration console's list is mounted. */
export function useSecuritySignalLive({ filters, readAt }: SecuritySignalLiveOptions = {}): SecuritySignalLive {
  const queryClient = useQueryClient();
  const url = useStreamUrl();
  const seen = useRef(new Set<string>());
  const [fresh, setFresh] = useState(0);
  // A drop the browser reconnects from: the list is read again on open.
  const dropped = useRef(false);
  // The stream failed for good: the timer reads the list instead.
  const [closed, setClosed] = useState(false);
  // The server reported a feed that cannot publish: the timer reads the list
  // until a signal frame arrives or the report stops repeating.
  const [degraded, setDegraded] = useState(false);
  // The latest filters, for the frame handler the shared source keeps.
  const filtersRef = useRef(filters);
  filtersRef.current = filters;

  // A read of the list (a filter change, "Show", a reconnect) shows every
  // signal up to it: the count starts again.
  useEffect(() => {
    seen.current.clear();
    setFresh(0);
  }, [readAt, filters]);

  const listKey = useMemo(() => getListSecuritySignalsQueryKey(), []);
  const readAgain = useCallback(() => {
    seen.current.clear();
    setFresh(0);
    void queryClient.invalidateQueries({ queryKey: listKey });
  }, [queryClient, listKey]);

  // A degraded feed has lost frames by definition, so when the report ends
  // (a signal frame arrived, or it stopped repeating) the list is read once
  // more: whatever was missed meanwhile shows up.
  const degradedTimer = useRef<number | undefined>(undefined);
  const isDegraded = useRef(false);
  const endDegraded = useCallback(() => {
    window.clearTimeout(degradedTimer.current);
    degradedTimer.current = undefined;
    if (!isDegraded.current) return;
    isDegraded.current = false;
    setDegraded(false);
    readAgain();
  }, [readAgain]);
  useEffect(() => () => window.clearTimeout(degradedTimer.current), []);

  useSharedEventSource(
    url,
    'security-signals:all',
    {
      [SECURITY_SIGNAL_STREAM_EVENT]: (event: MessageEvent) => {
        const frame = parseSecuritySignalFrame(String(event.data));
        if (frame === null) return;
        // A frame arrived: the feed carries signals again, and the read that
        // ends the report also lists this signal.
        if (isDegraded.current) {
          endDegraded();
          return;
        }
        if (!frameMatchesFilters(frame, filtersRef.current, true)) return;
        if (seen.current.has(frame.signal_id)) return;
        seen.current.add(frame.signal_id);
        setFresh(seen.current.size);
      },
      [SECURITY_SIGNAL_DEGRADED_EVENT]: (event: MessageEvent) => {
        let raw: unknown;
        try {
          raw = JSON.parse(String(event.data));
        } catch {
          return;
        }
        if (!SecuritySignalStreamDegraded.safeParse(raw).success) return;
        isDegraded.current = true;
        setDegraded(true);
        window.clearTimeout(degradedTimer.current);
        degradedTimer.current = window.setTimeout(endDegraded, SECURITY_SIGNAL_DEGRADED_HOLD_MS);
      },
    },
    {
      onOpen: () => {
        // Back after a drop: frames may have been lost meanwhile.
        if (dropped.current) readAgain();
        dropped.current = false;
        setClosed(false);
      },
      onError: (_event, readyState) => {
        // CONNECTING (0): the browser reconnects by itself. CLOSED (2): the
        // stream failed for good; the timer below is then the only refresh.
        dropped.current = readyState === 0;
        if (readyState === 2) setClosed(true);
      },
    },
  );

  // The timer runs only without a working stream: while the stream is up and
  // healthy the list changes only when the reader asks ("Show") or after a
  // reconnect.
  const timed = closed || degraded;
  useEffect(() => {
    if (!timed) return undefined;
    const timer = window.setInterval(readAgain, SECURITY_SIGNAL_LIVE_REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [timed, readAgain]);

  return { degraded, fresh, showNew: readAgain };
}
