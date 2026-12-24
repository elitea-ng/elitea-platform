/**
 * One wiki generation, owned once for the whole workspace (issue 3989): the
 * header's Generate split button, the tree's progress card and the empty
 * state's hero all read and drive this one run.
 *
 * Moved out of the old generation panel, which held it inside a component
 * that was always on screen. The rules it kept are unchanged:
 *
 * - EXACTLY ONE POLLER (`useWikiGeneration`): `custom_events` is read-once.
 * - RESUME AFTER RELOAD (DWIKI-006): a running invocation is remembered and
 *   polled again on the next load, rather than showing idle over a run that
 *   is still going.
 * - RUNNING is "there is an invocation and it has not settled", not "the
 *   reducer said running": a resumed run's first poll can carry no events.
 * - Regenerating an existing wiki is confirmed first; while the listing has
 *   not said whether one exists, Generate waits.
 * - ONE PAGE WRITTEN AGAIN (issue 3994 L7) is a run of `generate_page`,
 *   shown in the same card (`kind: 'page'`) and resumed the same way, from
 *   its own storage key.
 */
import { useCallback, useMemo, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import { invocationIdFrom } from '@/entities/provider-run';
import type { ToolkitSettings } from '@/entities/wiki';
import { useWikiGeneration, type GenerationState } from '@/features/wiki-generation';
import {
  cancelDeepWikiInvocation,
  getDeepWikiInvocation,
  invokeDeepWikiTool,
  useGetDeepWikiSlots,
} from '@/shared/api/generated/deepwiki/deepwiki';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';

import { createGenerationStorage, createPageRegenerationStorage } from '../lib/generationStorage';
import { generationDefaults, generationParameters, runPages } from '../lib/generationParameters';
import { wireId } from '@elitea/client-core/ids';

const WIKI_TOOLKIT_NAME = 'wikis';
const TOOL = 'generate_wiki';
const PAGE_TOOL = 'generate_page';
type RunTool = typeof TOOL | typeof PAGE_TOOL;
/** The legacy cadence for the slots poll. */
const SLOTS_REFETCH_MS = 5000;

export type PlannerMode = 'deepagents' | 'cluster';

export interface GenerationRunInput {
  readonly projectId: string;
  readonly toolkitId: string | undefined;
  readonly settings: ToolkitSettings | undefined;
  /** Whether a wiki exists; undefined until the listing answers. */
  readonly hasWiki: boolean | undefined;
}

interface SlotsBody {
  readonly can_start?: boolean;
  readonly total?: number;
  readonly active?: number;
}

/** Free and total generation slots, or undefined until the first answer. */
function slotsOf(data: unknown): { readonly free: number; readonly total: number; readonly canStart: boolean } | undefined {
  if (data === undefined) return undefined;
  const body = unwrapBody(data) as SlotsBody | undefined;
  const total = body?.total ?? 0;
  return { free: Math.max(total - (body?.active ?? 0), 0), total, canStart: body?.can_start !== false };
}

function messageOf(cause: unknown): string {
  return cause instanceof Error ? cause.message : String(cause);
}

/** The invocation in flight and when it started; seeded from storage so a reload resumes it. */
function useInvocation(projectId: string, toolkitId: string | undefined) {
  const storage = useMemo(() => createGenerationStorage(projectId, toolkitId ?? 'none'), [projectId, toolkitId]);
  const pageStorage = useMemo(() => createPageRegenerationStorage(projectId, toolkitId ?? 'none'), [projectId, toolkitId]);
  const [run, setRun] = useState<{ id: string; startedAt: number; tool: RunTool } | null>(() => {
    if (toolkitId === undefined) return null;
    const page = pageStorage.load();
    if (page !== null) return { id: page.invocationId, startedAt: page.startedAt, tool: PAGE_TOOL };
    const stored = storage.load();
    return stored === null ? null : { id: stored.invocationId, startedAt: stored.startedAt, tool: TOOL };
  });
  return { storage, pageStorage, run, setRun };
}

function useRunControls(input: GenerationRunInput, invocation: ReturnType<typeof useInvocation>) {
  const { projectId, settings } = input;
  const { storage, pageStorage, run, setRun } = invocation;
  // The run's choice, else what the settings form saved (issue 3994 L8), else
  // the defaults: a saved planner is the one the popover starts on.
  const defaults = generationDefaults(settings);
  const [plannerChoice, setPlanner] = useState<PlannerMode | null>(null);
  const [testsChoice, setExcludeTests] = useState<boolean | null>(null);
  const planner = plannerChoice ?? defaults.planner;
  const excludeTests = testsChoice ?? defaults.excludeTests;
  const [startError, setStartError] = useState<string | null>(null);
  const [stopping, setStopping] = useState(false);
  // The run the user stopped: its "error" ending is a stop, not a failure.
  const [stoppedId, setStoppedId] = useState<string | number | null>(null);

  const start = useCallback(async () => {
    setStartError(null);
    const parameters = settings === undefined ? null : generationParameters(settings);
    if (parameters === null) {
      setStartError(t('deepwiki.generate.noSource', 'The toolkit names no source. Set code_toolkit for a repository toolkit to clone, or choose an artifact folder to read.'));
      return;
    }
    try {
      const response = await invokeDeepWikiTool(wireId(projectId), WIKI_TOOLKIT_NAME, TOOL, {
        configuration: { parameters },
        parameters: { query: 'GO', planner_type: planner, exclude_tests: planner === 'cluster' ? excludeTests : null },
      });
      const id = invocationIdFrom(
        unwrapBody(response),
        t('deepwiki.generate.noInvocation', 'The provider accepted the request but returned no invocation to follow.'),
      );
      const startedAt = Date.now();
      storage.save({ invocationId: id, startedAt });
      setRun({ id, startedAt, tool: TOOL });
    } catch (cause) {
      setStartError(messageOf(cause));
    }
  }, [excludeTests, planner, projectId, settings, storage, setRun]);

  // One page of the newest version written again (issue 3994 L7).
  const regeneratePage = useCallback(
    async (pageKey: string, wikiVersionId: string) => {
      setStartError(null);
      const parameters = settings === undefined ? null : generationParameters(settings);
      if (parameters === null) return;
      try {
        const response = await invokeDeepWikiTool(wireId(projectId), WIKI_TOOLKIT_NAME, PAGE_TOOL, {
          configuration: { parameters },
          parameters: { page_key: pageKey, wiki_version_id: wikiVersionId },
        });
        const id = invocationIdFrom(
          unwrapBody(response),
          t('deepwiki.generate.noInvocation', 'The provider accepted the request but returned no invocation to follow.'),
        );
        const startedAt = Date.now();
        pageStorage.save({ invocationId: id, startedAt });
        setRun({ id, startedAt, tool: PAGE_TOOL });
      } catch (cause) {
        setStartError(messageOf(cause));
      }
    },
    [projectId, settings, pageStorage, setRun],
  );

  // Stopping is a DELETE on the invocation, the facade's cancel; the poll
  // that follows reports Stopped, which the reducer reads as an error status.
  const stop = useCallback(async () => {
    if (run === null) return;
    setStopping(true);
    try {
      await cancelDeepWikiInvocation(wireId(projectId), WIKI_TOOLKIT_NAME, run.tool, run.id);
      setStoppedId(run.id);
    } catch (cause) {
      setStartError(messageOf(cause));
    } finally {
      setStopping(false);
    }
  }, [run, projectId]);

  return {
    planner,
    setPlanner,
    excludeTests,
    setExcludeTests,
    startError,
    setStartError,
    stopping,
    stoppedId,
    start,
    stop,
    regeneratePage,
  };
}

/**
 * The run's state as the card shows it. A user's stop is its own ending: the
 * cancel reads back as an error, but the user asked for it, so it is not one.
 */
function runStatus(
  run: { readonly id: string | number } | null,
  running: boolean,
  stoppedId: string | number | null,
  status: GenerationState['status']['status'],
) {
  if (run === null) return 'idle' as const;
  if (running) return 'running' as const;
  if (status === 'error' && stoppedId === run.id) return 'stopped' as const;
  return status;
}

export function useGenerationRun(input: GenerationRunInput) {
  const { projectId, toolkitId, settings, hasWiki } = input;
  const queryClient = useQueryClient();
  const invocation = useInvocation(projectId, toolkitId);
  const { storage, pageStorage, run, setRun } = invocation;
  const controls = useRunControls(input, invocation);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const available = toolkitId !== undefined && settings !== undefined;

  const slotsQuery = useGetDeepWikiSlots(wireId(projectId), {
    query: { refetchInterval: SLOTS_REFETCH_MS, retry: false, enabled: available },
  });
  const slots = slotsOf(slotsQuery.data);

  const onSettled = useCallback(
    (state: GenerationState) => {
      // Forget the run: a reload after this must not poll a finished invocation.
      storage.clear();
      pageStorage.clear();
      if (state.status.status === 'completed') void queryClient.invalidateQueries({ queryKey: ['deepwiki'] });
    },
    [queryClient, storage, pageStorage],
  );
  const generation = useWikiGeneration(run?.id ?? null, {
    poll: async (id) =>
      unwrapBody(await getDeepWikiInvocation(wireId(projectId), WIKI_TOOLKIT_NAME, run?.tool ?? TOOL, id)) as never,
    onSettled,
  });
  const status = generation.status.status;
  const settled = status === 'completed' || status === 'error';
  const running = run !== null && !settled;
  const { stoppedId, ...exposed } = controls;
  const pages = useMemo(() => runPages(generation.thinkingSteps), [generation.thinkingSteps]);

  return {
    available,
    /** A whole wiki, or one page of it written again (issue 3994 L7). */
    kind: run?.tool === PAGE_TOOL ? ('page' as const) : ('wiki' as const),
    slots,
    canStart: slots?.canStart !== false,
    /** Undefined while the listing has not said whether a wiki exists: Generate waits. */
    hasWiki,
    running,
    /** A run was started or resumed here and not dismissed: its card is shown. */
    shown: run !== null || controls.startError !== null,
    status: runStatus(run, running, stoppedId, status),
    message: generation.status.message,
    steps: generation.thinkingSteps,
    startedAt: run?.startedAt ?? null,
    counts: pages.counts,
    written: pages.written,
    ...exposed,
    confirmOpen,
    /** Generate: confirmed first when it would replace a wiki. */
    request: () => {
      if (hasWiki) setConfirmOpen(true);
      else void controls.start();
    },
    confirm: () => {
      setConfirmOpen(false);
      void controls.start();
    },
    cancelConfirm: () => {
      setConfirmOpen(false);
    },
    /** Close a settled run's card. */
    dismiss: () => {
      setRun(null);
      controls.setStartError(null);
    },
  };
}

export type GenerationRun = ReturnType<typeof useGenerationRun>;
