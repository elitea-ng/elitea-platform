/**
 * The live feed of the signal list (ADR-0058 section 4, E5.12, issue 2414):
 *
 *   GET /admin/security_signals/stream   text/event-stream
 *                                        security.signals.view, or
 *                                        security.signals.project.view in a project
 *
 * The server sends one `security_signal.recorded` frame per new signal that
 * the caller may see: its id, its project (null for the platform), its type
 * and its severity, never content. A frame does not become a row by itself:
 * it counts towards the "new signals" bar, and showing them reads the list
 * again through the read routes, which check scope again. The project view
 * (`projectId` set) counts only its project's frames.
 *
 * The tab holds one connection, shared by every list (`useSharedEventSource`).
 * Delivery is at most once, so the list is also read again when the stream
 * comes back after a drop and on a timer; a stream that failed for good
 * (no permission, the live-update plane off) leaves the timer.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import { getListSecuritySignalsQueryKey } from '@/shared/api/generated/admin/admin';
import { SecuritySignalStreamFrame, type SecuritySignalStreamFrameOutput } from '@/shared/api/generated/model/securitySignalStreamFrame.zod';
import { getListProjectSecuritySignalsQueryKey } from '@/shared/api/generated/settings/settings';
import { useSharedEventSource } from '@/shared/api/sse';
import { getConfig } from '@/shared/config';

/** The SSE event name of a frame. */
const SECURITY_SIGNAL_STREAM_EVENT = 'security_signal.recorded';

/** How often the list is read again without a frame (frames may be lost). */
const SECURITY_SIGNAL_LIVE_REFRESH_MS = 120_000;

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
  return useMemo(() => (serverUrl ? `${serverUrl}/admin/security_signals/stream` : null), [serverUrl]);
}

interface SecuritySignalLive {
  /** How many new signals arrived since the list was last read. */
  readonly fresh: number;
  /** Reads the list again, which shows them. */
  readonly showNew: () => void;
}

/** Follow the live feed while the list is mounted. */
export function useSecuritySignalLive(projectId?: number): SecuritySignalLive {
  const queryClient = useQueryClient();
  const url = useStreamUrl();
  const seen = useRef(new Set<string>());
  const [fresh, setFresh] = useState(0);
  // A drop the browser reconnects from: the list is read again on open.
  const dropped = useRef(false);

  const listKey = useMemo(
    () => (projectId === undefined ? getListSecuritySignalsQueryKey() : getListProjectSecuritySignalsQueryKey(String(projectId))),
    [projectId],
  );
  const readAgain = useCallback(() => {
    seen.current.clear();
    setFresh(0);
    void queryClient.invalidateQueries({ queryKey: listKey });
  }, [queryClient, listKey]);

  useSharedEventSource(
    url,
    `security-signals:${projectId ?? 'all'}`,
    {
      [SECURITY_SIGNAL_STREAM_EVENT]: (event: MessageEvent) => {
        const frame = parseSecuritySignalFrame(String(event.data));
        if (frame === null) return;
        if (projectId !== undefined && frame.project_id !== projectId) return;
        if (seen.current.has(frame.signal_id)) return;
        seen.current.add(frame.signal_id);
        setFresh(seen.current.size);
      },
    },
    {
      onOpen: () => {
        // Back after a drop: frames may have been lost meanwhile.
        if (dropped.current) readAgain();
        dropped.current = false;
      },
      onError: (_event, readyState) => {
        // CONNECTING (0): the browser reconnects by itself. CLOSED (2): the
        // stream failed for good; the timer below is then the only refresh.
        dropped.current = readyState === 0;
      },
    },
  );

  // The timer: a lost frame is never more than one period late. With the
  // stream closed for good it is the only refresh.
  useEffect(() => {
    const timer = window.setInterval(readAgain, SECURITY_SIGNAL_LIVE_REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [readAgain]);

  return { fresh, showNew: readAgain };
}
