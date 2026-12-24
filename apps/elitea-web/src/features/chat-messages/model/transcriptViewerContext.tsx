import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from 'react';

import { findPriorityRun, type ExecutionRunNode } from '../lib/transcriptRuns';
import type { HitlResumePayload } from '../ui/chat-hitl-actions/ChatHitlActions';
import type { ApplicationAnswerStaticPause } from '../ui/chat-box/ApplicationAnswer.types';
import type { ProjectId } from '@elitea/client-core/ids';

type TranscriptViewerMode = 'closed' | 'split' | 'full';

export interface TranscriptViewerContextValue {
  readonly runs: readonly ExecutionRunNode[];
  readonly activeRunId: string | undefined;
  readonly activeRun: ExecutionRunNode | undefined;
  readonly viewerMode: TranscriptViewerMode;
  readonly railOpen: boolean;
  readonly openRun: (runId: string) => void;
  readonly openPriorityRun: () => void;
  readonly closeViewer: () => void;
  readonly toggleFullView: () => void;
  readonly toggleRail: () => void;
  readonly getRun: (runId: string) => ExecutionRunNode | undefined;
  readonly getBreadcrumbChain: (runId: string) => readonly ExecutionRunNode[];
  readonly onSteerRun?: ((runId: string, text: string) => Promise<void> | void) | undefined;
  readonly onStopRun?: ((messageId: string) => void) | undefined;
  readonly isStopping?: boolean | undefined;
  readonly hideHitlActions?: boolean | undefined;
  readonly onHitlResume?: ((payload: HitlResumePayload) => void) | undefined;
  readonly staticPause?: ApplicationAnswerStaticPause | undefined;
  readonly staticPauseMessageId?: string | undefined;
  readonly projectId?: ProjectId | undefined;
}

const TranscriptViewerContext = createContext<TranscriptViewerContextValue | undefined>(undefined);

export function useTranscriptViewer(): TranscriptViewerContextValue | undefined {
  return useContext(TranscriptViewerContext);
}

export interface TranscriptViewerProviderProps {
  readonly runs: readonly ExecutionRunNode[];
  readonly onSteerRun?: ((runId: string, text: string) => Promise<void> | void) | undefined;
  readonly onStopRun?: ((messageId: string) => void) | undefined;
  readonly isStopping?: boolean | undefined;
  readonly hideHitlActions?: boolean | undefined;
  readonly onHitlResume?: ((payload: HitlResumePayload) => void) | undefined;
  readonly staticPause?: ApplicationAnswerStaticPause | undefined;
  readonly staticPauseMessageId?: string | undefined;
  readonly projectId?: ProjectId | undefined;
  readonly children: ReactNode;
}

export function TranscriptViewerProvider({
  runs,
  onSteerRun,
  onStopRun,
  isStopping,
  hideHitlActions,
  onHitlResume,
  staticPause,
  staticPauseMessageId,
  projectId,
  children,
}: TranscriptViewerProviderProps): ReactNode {
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined);
  const [viewerMode, setViewerMode] = useState<TranscriptViewerMode>('closed');
  const [railOpen, setRailOpen] = useState<boolean>(() => (typeof window === 'undefined' ? true : window.innerWidth >= 1600));

  const runById = useMemo(() => new Map(runs.map((run) => [run.id, run])), [runs]);

  const activeRun = useMemo(() => {
    if (selectedId && runById.has(selectedId)) return runById.get(selectedId);
    return findPriorityRun(runs);
  }, [runById, runs, selectedId]);

  const openRun = useCallback((runId: string) => {
    if (!runById.has(runId)) return;
    setSelectedId(runId);
    setViewerMode((prev) => (prev === 'closed' ? 'split' : prev));
  }, [runById]);

  const openPriorityRun = useCallback(() => {
    const priority = findPriorityRun(runs);
    if (!priority) return;
    setSelectedId(priority.id);
    setViewerMode((prev) => (prev === 'closed' ? 'split' : prev));
    setRailOpen(true);
  }, [runs]);

  const closeViewer = useCallback(() => {
    setViewerMode('closed');
  }, []);

  const toggleFullView = useCallback(() => {
    setViewerMode((prev) => {
      const next = prev === 'full' ? 'split' : 'full';
      if (next === 'full') setRailOpen(true);
      return next;
    });
  }, []);

  const toggleRail = useCallback(() => {
    setRailOpen((prev) => !prev);
  }, []);

  const getRun = useCallback((runId: string) => runById.get(runId), [runById]);

  const getBreadcrumbChain = useCallback((runId: string): readonly ExecutionRunNode[] => {
    const chain: ExecutionRunNode[] = [];
    const seen = new Set<string>();
    let cursor = runById.get(runId);
    while (cursor && !seen.has(cursor.id)) {
      seen.add(cursor.id);
      chain.unshift(cursor);
      cursor = cursor.parentId ? runById.get(cursor.parentId) : undefined;
    }
    return chain;
  }, [runById]);

  const actions = useMemo(() => ({
    openRun,
    openPriorityRun,
    closeViewer,
    toggleFullView,
    toggleRail,
    getRun,
    getBreadcrumbChain,
  }), [openRun, openPriorityRun, closeViewer, toggleFullView, toggleRail, getRun, getBreadcrumbChain]);

  const controlOptions = useMemo(() => ({
    onSteerRun,
    onStopRun,
    isStopping,
    hideHitlActions,
    onHitlResume,
    staticPause,
    staticPauseMessageId,
    projectId,
  }), [onSteerRun, onStopRun, isStopping, hideHitlActions, onHitlResume, staticPause, staticPauseMessageId, projectId]);

  const value = useMemo<TranscriptViewerContextValue>(() => ({
    runs,
    activeRunId: activeRun?.id,
    activeRun,
    viewerMode,
    railOpen,
    ...actions,
    ...controlOptions,
  }), [runs, activeRun, viewerMode, railOpen, actions, controlOptions]);

  return <TranscriptViewerContext value={value}>{children}</TranscriptViewerContext>;
}
