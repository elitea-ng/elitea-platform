/**
 * One synchronous "Run tool" press, and what it settled on.
 *
 * `../../api/toolkitTestRun.ts`'s `testToolkitTool` never rejects — it folds
 * every branch of `POST /elitea_core/test_tool/prompt_lib/{projectId}/{toolId}`
 * into one closed `TestToolkitToolOutcome` union — so this hook holds a single
 * outcome value and an `isRunning` flag, and has no error channel of its own.
 * A `try`/`catch` here would be dead code by construction.
 *
 * WHY A HOOK AND NOT `useMutation`. React Query's mutation state is keyed by
 * nothing and reset by no one; this pane must clear the previous result the
 * moment the picked tool changes, or a failure from the tool you just stopped
 * looking at stays on screen under the new tool's arguments. `reset()` is that
 * clearing, and it is called from the tool picker.
 *
 * THE LAST PRESS WINS. Two presses in flight settle in whatever order the
 * server answers, and rendering the slower one would show a result the user did
 * not ask for last. A monotonically increasing token records which press is
 * current; an outcome that arrives for an older one is dropped.
 *
 * `lastRun` names the tool a result answers and, for a request this page saw
 * settle, its round trip (issue 3955): admission and queueing included, so it
 * is labelled a round trip, not the tool's own run time. A result read by
 * polling after the bounded wait names the tool with no duration; one
 * recovered after a reload names neither. It is set only for a result the
 * tool produced (`ok`, `toolError`): a refusal ran nothing.
 */
import { useCallback, useEffect, useRef, useState } from 'react';

import type { TestToolkitToolOutcome } from '../../api/toolkitTestRun';
import type { TestToolRunSummary } from './TestToolResultPanel';
import { readToolkitToolResult, startIndexTest, testToolkitTool } from '../../api/toolkitTestRun';
import { forgetToolkitTest, recalledToolkitTest, rememberToolkitTest, rememberToolkitTestOutcome } from '../../api/toolkitTestRecovery';
import type { ProjectId, ToolkitId } from '@elitea/client-core/ids';

export interface UseToolkitTestToolRunParams {
  readonly projectId: ProjectId | undefined;
  readonly toolkitId: ToolkitId | undefined;
}

export interface UseToolkitTestToolRunResult {
  readonly rememberAuthorization: (reference: string) => void;
  readonly getAuthorizationReference: () => string | undefined;
  /** The settled outcome of the most recent press, or `undefined` before the first one. */
  readonly outcome: TestToolkitToolOutcome | undefined;
  /** The tool and duration of the call `outcome` settled, when this page made it. */
  readonly lastRun: TestToolRunSummary | undefined;
  readonly isRunning: boolean;
  /** Runs one tool. Resolves when the outcome has settled (or been superseded). */
  readonly run: (toolName: string, toolParams: Readonly<Record<string, unknown>>) => Promise<void>;
  /** Drops the outcome on screen. Call it when the thing the outcome was about changes. */
  readonly reset: () => void;
  readonly authorize: (reference: string) => Promise<void>;
  readonly skip: () => void;
}

/** The summary of a call that settled; none for one still running or waiting for authorization, whose duration is not the tool's. */
function settledRun(settled: TestToolkitToolOutcome, toolName: string, startedAt?: number): TestToolRunSummary | undefined {
  if (settled.kind !== 'ok' && settled.kind !== 'toolError') return undefined;
  return startedAt === undefined ? { toolName } : { toolName, durationMs: performance.now() - startedAt };
}

export function useToolkitTestToolRun({ projectId, toolkitId }: UseToolkitTestToolRunParams): UseToolkitTestToolRunResult {
  const [outcome, setOutcome] = useState<TestToolkitToolOutcome | undefined>(undefined);
  const [isRunning, setIsRunning] = useState(false);
  const [lastRun, setLastRun] = useState<TestToolRunSummary | undefined>(undefined);

  /** The press whose answer this component still wants. */
  const currentPressRef = useRef(0);
  /** True while an `index_data` start request is on the wire, so a second press cannot start a second run. */
  const indexStartInFlightRef = useRef(false);
  const authorizationReference = useRef<string | undefined>(undefined);
  const getAuthorizationReference = useCallback(() => authorizationReference.current, []);
  const rememberAuthorization = useCallback((reference: string) => {
    if (/^[A-Za-z0-9_-]{43}$/.test(reference)) authorizationReference.current = reference;
  }, []);
  const pendingRef = useRef<{ toolName: string; toolParams: Readonly<Record<string, unknown>>; press: number } | undefined>(undefined);
  /** False after unmount, so a late answer never sets state on a dead component. */
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (outcome?.kind !== 'timeout' || !outcome.taskId) return;
    const taskId = outcome.taskId;
    const lookup = outcome.lookup;
    const press = currentPressRef.current;
    let cancelled = false;
    const timer = setTimeout(() => {
      void readToolkitToolResult({ projectId, toolkitId, taskId, ...(lookup ? { lookup } : {}) }).then((result) => {
        if (cancelled || !mountedRef.current || press !== currentPressRef.current) return;
        if (result.kind === 'authorizationRequired' && result.retry) pendingRef.current = { ...result.retry, press };
        setOutcome(result);
        rememberToolkitTestOutcome(projectId, toolkitId, result);
        if (result.kind !== 'timeout') {
          setIsRunning(false);
          const polled = pendingRef.current;
          setLastRun(polled ? settledRun(result, polled.toolName) : undefined);
          if (result.kind !== 'authorizationRequired') pendingRef.current = undefined;
        }
      });
    }, 2000);
    return () => { cancelled = true; clearTimeout(timer); };
  }, [outcome, projectId, toolkitId]);

  const reset = useCallback(() => {
    forgetToolkitTest(projectId, toolkitId);
    // The press counter moves too: a run in flight when the tool changes must
    // not land on the new tool's empty result panel.
    currentPressRef.current += 1;
    pendingRef.current = undefined;
    setOutcome(undefined);
    setLastRun(undefined);
    setIsRunning(false);
  }, [projectId, toolkitId]);

  const run = useCallback(
    async (toolName: string, toolParams: Readonly<Record<string, unknown>>): Promise<void> => {
      if (toolName === 'index_data' && indexStartInFlightRef.current) return;
      currentPressRef.current += 1;
      const press = currentPressRef.current;
      setOutcome(undefined);
      setLastRun(undefined);
      setIsRunning(true);

      const savedParams = structuredClone(toolParams);
      pendingRef.current = undefined;
      if (toolName === 'index_data') {
        // No recovery bookkeeping: a reload that re-presses Run gets the active run's 409 (`indexBusy`).
        indexStartInFlightRef.current = true;
        const started = await startIndexTest({ projectId, toolkitId, toolParams: savedParams }).finally(() => { indexStartInFlightRef.current = false; });
        if (!mountedRef.current || press !== currentPressRef.current) return;
        setOutcome(started);
        setIsRunning(false);
        return;
      }
      const requestId = crypto.randomUUID();
      rememberToolkitTest(projectId, toolkitId, requestId, 'request');
      const startedAt = performance.now();
      const settled = await testToolkitTool({ requestId, projectId, toolkitId, toolName, toolParams: savedParams, ...(authorizationReference.current ? { authorizationReference: authorizationReference.current } : {}) });

      if (!mountedRef.current || press !== currentPressRef.current) return;
      setLastRun(settledRun(settled, toolName, startedAt));
      if (settled.kind === 'authorizationRequired' || settled.kind === 'timeout') pendingRef.current = { toolName, toolParams: savedParams, press };
      rememberToolkitTestOutcome(projectId, toolkitId, settled);
      setOutcome(settled);
      setIsRunning(false);
    },
    [projectId, toolkitId],
  );

  useEffect(() => {
    currentPressRef.current += 1;
    authorizationReference.current = undefined;
    pendingRef.current = undefined;
    setIsRunning(false);
    setLastRun(undefined);
    const saved = recalledToolkitTest(projectId, toolkitId);
    setOutcome(saved ? { kind: 'timeout', ...saved, message: 'Retrieving the saved tool execution result.' } : undefined);
  }, [projectId, toolkitId]);
  const authorize = useCallback(async (reference: string) => {
    const pending = pendingRef.current;
    if (!pending || !mountedRef.current || pending.press !== currentPressRef.current || !/^[A-Za-z0-9_-]{43}$/.test(reference)) return;
    authorizationReference.current = reference;
    pendingRef.current = undefined;
    setIsRunning(true);
    const requestId = crypto.randomUUID();
    rememberToolkitTest(projectId, toolkitId, requestId, 'request');
    const startedAt = performance.now();
    const settled = await testToolkitTool({ requestId, projectId, toolkitId, toolName: pending.toolName, toolParams: pending.toolParams, authorizationReference: reference });
    if (!mountedRef.current || pending.press !== currentPressRef.current) return;
    setLastRun(settledRun(settled, pending.toolName, startedAt));
    rememberToolkitTestOutcome(projectId, toolkitId, settled);
    setOutcome(settled);
    setIsRunning(false);
    if (settled.kind === 'authorizationRequired' || settled.kind === 'timeout') pendingRef.current = pending;
  }, [projectId, toolkitId]);
  const skip = useCallback(() => { reset(); setOutcome({ kind: 'skipped' }); }, [reset]);
  return { outcome, lastRun, isRunning, run, reset, authorize, skip, rememberAuthorization, getAuthorizationReference };
}
