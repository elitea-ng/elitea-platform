/**
 * Data layer of Console › Security signals › Signals (ADR-0058 decision 9,
 * E5.4a, issue 2406): the filtered, paged list and one signal's detail.
 * Every call goes through the GENERATED fetchers.
 *
 * Central (no `projectId`):
 *   GET /console/security_signals               security.signals.view
 *   GET /console/security_signals/{signal_id}
 * One project (`projectId` set; the project view, E5.11, issue 2413):
 *   GET /elitea_core/security_signals/prompt_lib/{project_id}
 *   GET /elitea_core/security_signals/prompt_lib/{project_id}/{signal_id}
 *                                             security.signals.project.view
 *
 * With a project set no central route is ever called, and the project is the
 * path's, never a `project_id` filter (the project route refuses one).
 */
import { keepPreviousData, useInfiniteQuery, useQuery } from '@tanstack/react-query';

import {
  getGetSecuritySignalQueryKey,
  getListSecuritySignalsQueryKey,
  getSecuritySignal,
  listSecuritySignals,
} from '@/shared/api/generated/admin/admin';
import type {
  ListSecuritySignalsParams,
  SecuritySignalDetail,
  SecuritySignalList,
  SecuritySignalSummary,
} from '@/shared/api/generated/model';
import {
  getGetProjectSecuritySignalQueryKey,
  getListProjectSecuritySignalsQueryKey,
  getProjectSecuritySignal,
  listProjectSecuritySignals,
} from '@/shared/api/generated/settings/settings';
import { parseObjectId, type ProjectId } from '@elitea/client-core/ids';

export type { SecuritySignalDetail, SecuritySignalSummary };

/** How many signals one page asks for. */
const SECURITY_SIGNAL_PAGE = 50;

export const SIGNAL_TRIAGE_FILTERS = ['open', 'new', 'acknowledged', 'resolved', 'false_positive'] as const;

/** The filter bar's state; an empty string filters nothing. */
export interface SecuritySignalFilters {
  /** Calendar days, `yyyy-mm-dd`, both inside the range. */
  readonly from: string;
  readonly to: string;
  readonly category: string;
  readonly type: string;
  /** One severity, or '' for all. */
  readonly severity: string;
  readonly minConfidence: string;
  /** A project id (a GUID) as typed. Ignored when the page has a fixed project. */
  readonly project: string;
  /** `include` also reads the platform partition (alone, when no project is typed); '' leaves it to the project filter. Ignored when the page has a fixed project. */
  readonly platform: string;
  readonly agent: string;
  readonly actorRole: string;
  readonly triage: string;
}

export const NO_SECURITY_SIGNAL_FILTERS: SecuritySignalFilters = {
  from: '',
  to: '',
  category: '',
  type: '',
  severity: '',
  minConfidence: '',
  project: '',
  platform: '',
  agent: '',
  actorRole: '',
  triage: '',
};

/** The start of a calendar day in the viewer's time zone, `days` days after it. */
function dayStart(day: string, days: number): Date {
  const [year = 0, month = 1, date = 1] = day.split('-').map(Number);
  const at = new Date(2000, 0, 1);
  at.setFullYear(year, month - 1, date + days);
  return at;
}

/** A typed id: a GUID, or undefined when the field is empty or not one. */
function typedId(raw: string): string | undefined {
  return parseObjectId(raw.trim()) ?? undefined;
}

/** The id fields that hold something that is not an id: the list is then not read (never an unfiltered list under a filter). */
export function invalidIdFields(filters: SecuritySignalFilters, central: boolean): ('project' | 'agent')[] {
  const bad: ('project' | 'agent')[] = [];
  if (central && filters.project.trim() !== '' && typedId(filters.project) === undefined) bad.push('project');
  if (filters.agent.trim() !== '' && typedId(filters.agent) === undefined) bad.push('agent');
  return bad;
}

/** Whether the range ends before it starts. */
export function reversedRange(filters: SecuritySignalFilters): boolean {
  return filters.from !== '' && filters.to !== '' && filters.to < filters.from;
}

function text(value: string): string | undefined {
  const trimmed = value.trim();
  return trimmed === '' ? undefined : trimmed;
}

/**
 * The query of one page under `filters`. `central` false (a fixed project)
 * never sends `project_id`.
 */
function securitySignalParams(
  filters: SecuritySignalFilters,
  central: boolean,
  cursor?: string,
): ListSecuritySignalsParams {
  const wire: ListSecuritySignalsParams = {
    limit: SECURITY_SIGNAL_PAGE,
    since: filters.from === '' ? undefined : dayStart(filters.from, 0).toISOString(),
    until: filters.to === '' ? undefined : dayStart(filters.to, 1).toISOString(),
    category: text(filters.category),
    type: text(filters.type),
    severity: filters.severity === '' ? undefined : [filters.severity],
    min_confidence: text(filters.minConfidence),
    project_id: central ? typedId(filters.project) : undefined,
    include_platform: central && filters.platform !== '' ? true : undefined,
    agent_id: typedId(filters.agent),
    actor_role: text(filters.actorRole),
    triage_state: text(filters.triage) as ListSecuritySignalsParams['triage_state'],
    cursor,
  };
  return Object.fromEntries(Object.entries(wire).filter(([, value]) => value !== undefined));
}

async function readPage(
  projectId: ProjectId | undefined,
  params: ListSecuritySignalsParams,
  signal: AbortSignal,
): Promise<SecuritySignalList> {
  const response =
    projectId === undefined
      ? await listSecuritySignals(params, { signal })
      : await listProjectSecuritySignals(String(projectId), params, { signal });
  // eliteaFetch rejects every non-2xx; the check keeps the error bodies of
  // the generated union out of the type.
  if (response.status !== 200 || !Array.isArray(response.data.signals)) {
    throw new Error('security signals: the server answered with an unrecognised body');
  }
  return response.data;
}

/** The signals under `filters`, newest first, one page at a time. */
export function useSecuritySignalList(filters: SecuritySignalFilters, projectId?: ProjectId) {
  const central = projectId === undefined;
  const base = securitySignalParams(filters, central);
  return useInfiniteQuery({
    // Its own segment: the generated plain query of the same operation keeps
    // a list body under the bare key, this one keeps pages.
    queryKey: [
      ...(central ? getListSecuritySignalsQueryKey(base) : getListProjectSecuritySignalsQueryKey(String(projectId), base)),
      'pages',
    ],
    enabled: !reversedRange(filters) && invalidIdFields(filters, central).length === 0,
    // A filter change keeps the rows on screen until the new answer arrives.
    placeholderData: keepPreviousData,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam, signal }) =>
      readPage(projectId, securitySignalParams(filters, central, pageParam), signal),
    getNextPageParam: (last) => last.next_cursor ?? undefined,
  });
}

async function readDetail(projectId: ProjectId | undefined, signalId: string, signal: AbortSignal) {
  const response =
    projectId === undefined
      ? await getSecuritySignal(signalId, { signal })
      : await getProjectSecuritySignal(String(projectId), signalId, { signal });
  if (response.status !== 200 || typeof response.data.signal_id !== 'string') {
    throw new Error('security signal: the server answered with an unrecognised body');
  }
  return response.data;
}

/** One signal's detail; nothing is read while `signalId` is null. */
export function useSecuritySignalDetail(signalId: string | null, projectId?: ProjectId) {
  const id = signalId ?? '';
  return useQuery({
    queryKey:
      projectId === undefined ? getGetSecuritySignalQueryKey(id) : getGetProjectSecuritySignalQueryKey(String(projectId), id),
    enabled: signalId !== null,
    queryFn: ({ signal }): Promise<SecuritySignalDetail> => readDetail(projectId, id, signal),
  });
}
