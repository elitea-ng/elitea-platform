/**
 * The life of one panel of the console assistant (ADR-0064 section 4, issue
 * 3831): it opens on the server (the one place a recent sign-in is asked), a
 * turn at a time is started and read, and it ends when the person closes it,
 * leaves the page, or the server's fifteen minutes pass.
 *
 * A refusal to open is not an error screen: the person is sent through the
 * sign-in the server named and comes back to the same page with the panel
 * opening again, or reads one sentence for the reason (`assistantMessages`).
 */
import { useCallback, useEffect, useRef, useState } from 'react';

import {
  reauthenticationUrl,
  saveReauthenticationDraft,
  takeReauthenticationDraft,
} from '@/shared/api/auth/reauthentication';
import { useExecutionEventStream } from '@/shared/api/sse';

import { assistantRefusal, closePanel, openPanel, startTurn, type AssistantRefusal } from './assistantApi';
import { EMPTY_TURN, turnFailed, turnFrame, turnStarted, type TurnState } from './assistantTurn';

const DRAFT_KEY = 'admin-assistant-open';

/** Navigation seam, so tests do not navigate jsdom. */
export interface PanelNavigator {
  readonly assign: (url: string) => void;
  readonly currentPath: () => string;
}

const browserNavigator: PanelNavigator = {
  assign: (url) => window.location.assign(url),
  currentPath: () => window.location.pathname + window.location.search,
};

/** True once, on the page the person returns to after the sign-in the panel asked for. */
export function takePanelReturn(currentPath: string): boolean {
  const kept = takeReauthenticationDraft(DRAFT_KEY) as { readonly page?: unknown } | undefined;
  return typeof kept?.page === 'string' && kept.page === currentPath;
}

export type PanelPhase = 'opening' | 'open' | 'ended' | 'refused';

export interface AssistantPanelState {
  readonly phase: PanelPhase;
  readonly refusal: AssistantRefusal | null;
  readonly personalData: 'shown' | 'hidden' | null;
  readonly turn: TurnState;
  /** A question could not be sent; the person may send it again. */
  readonly sendRefusal: AssistantRefusal | null;
  readonly send: (question: string) => void;
  readonly reopen: () => void;
}

export function useAssistantPanel(navigator: PanelNavigator = browserNavigator): AssistantPanelState {
  const [phase, setPhase] = useState<PanelPhase>('opening');
  const [refusal, setRefusal] = useState<AssistantRefusal | null>(null);
  const [sendRefusal, setSendRefusal] = useState<AssistantRefusal | null>(null);
  const [personalData, setPersonalData] = useState<'shown' | 'hidden' | null>(null);
  const [turn, setTurn] = useState<TurnState>(EMPTY_TURN);
  const [eventsUrl, setEventsUrl] = useState<string | null>(null);
  const panelId = useRef<string | null>(null);
  const counter = useRef(0);
  // The opening in flight that counts: an answer to an older one (a remount, "Open again") closes its panel at once.
  const attempt = useRef(0);
  const timer = useRef<number | undefined>(undefined);
  const nextId = useCallback(() => `item-${String((counter.current += 1))}`, []);

  const open = useCallback(() => {
    setPhase('opening');
    setRefusal(null);
    const mine = (attempt.current += 1);
    openPanel().then(
      (panel) => {
        if (mine !== attempt.current) {
          void closePanel(panel.panel_id);
          return;
        }
        panelId.current = panel.panel_id;
        setPersonalData(panel.personal_data);
        setPhase('open');
        const left = Date.parse(panel.expires_at) - Date.now();
        if (Number.isFinite(left)) {
          window.clearTimeout(timer.current);
          timer.current = window.setTimeout(
            () => {
              if (panelId.current === panel.panel_id) setPhase('ended');
            },
            Math.max(left, 0),
          );
        }
      },
      (error: unknown) => {
        if (mine !== attempt.current) return;
        const refused = assistantRefusal(error);
        if (refused.kind === 'sign_in') {
          const page = navigator.currentPath();
          const url = reauthenticationUrl(refused.request, page);
          if (url !== null) {
            saveReauthenticationDraft(DRAFT_KEY, { page });
            navigator.assign(url);
            return;
          }
          setRefusal({ kind: 'sealed_session' });
        } else setRefusal(refused);
        setPhase('refused');
      },
    );
  }, [navigator]);

  useEffect(() => {
    open();
    const leave = () => {
      if (panelId.current !== null) void closePanel(panelId.current, true);
    };
    window.addEventListener('pagehide', leave);
    return () => {
      window.removeEventListener('pagehide', leave);
      leave();
      panelId.current = null;
      attempt.current += 1;
      window.clearTimeout(timer.current);
    };
  }, [open]);

  const send = useCallback(
    (question: string) => {
      const id = panelId.current;
      if (id === null || question.trim() === '') return;
      setSendRefusal(null);
      setTurn((state) => turnStarted(state, question, nextId()));
      startTurn(id, question).then(
        (started) => setEventsUrl(started.events_url),
        (error: unknown) => {
          const refused = assistantRefusal(error);
          setSendRefusal(refused);
          setTurn((state) => turnFailed(state, nextId()));
          if (refused.kind === 'panel_closed') setPhase('ended');
        },
      );
    },
    [nextId],
  );

  const reopen = useCallback(() => {
    panelId.current = null;
    setTurn(EMPTY_TURN);
    setEventsUrl(null);
    setSendRefusal(null);
    open();
  }, [open]);

  useExecutionEventStream(turn.running ? eventsUrl : null, {
    onNodeEvent: (frame) => setTurn((state) => turnFrame(state, frame, nextId())),
    onFailed: () => setTurn((state) => turnFailed(state, nextId())),
    onError: () => setTurn((state) => turnFailed(state, nextId())),
  });

  return { phase, refusal, personalData, turn, sendRefusal, send, reopen };
}
