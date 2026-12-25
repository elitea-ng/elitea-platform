/**
 * DEV ONLY — the dev harness's (`devHarness.tsx`) side of several agents in
 * one thread (ADR-0050 decision 7f): the second agent (Reviewer) and the
 * participant ids a send's add gets (`floorAnswer`), and on `__harness`
 * (`floorHarness`) the bodies the adds sent (`participantPosts`, read by
 * e2e/desktop/desktop.multi-agent.spec.ts) and `playFloor()`, a message
 * addressed to Coder (local) and Reviewer (cloud) as the host plays it.
 *
 * A saved team (#3053): the project lists "Review crew" (Coder and Reviewer, Reviewer leads) and "Mixed crew" (an
 * agent of another project, so it cannot run here); the caller may list teams. A thread's meta write (the lead a team
 * thread's first send writes) is kept (`metaWrites`) and makes that lead the thread's from then on.
 */
import { idOrNone } from '@elitea/client-core/ids';
import type { AgentEvent } from '@/shared/desktop/workspaceIpc';

/** A GUID the harness gives an object by its number. */
export const guid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

/** The participant id each added entity gets: the user 7, Coder (application 5) 77, Reviewer (application 6) 88. */
const PARTICIPANT_IDS: Record<string, string> = { user: guid(7), [`application:${guid(5)}`]: guid(77), [`application:${guid(6)}`]: guid(88) };

interface AddedRow {
  entity_name: string;
  entity_meta?: { id?: string };
  entity_settings?: Record<string, unknown>;
}

/** Every `POST participants` body, as sent. */
const PARTICIPANT_POSTS: AddedRow[][] = [];

const REVIEWER = { id: guid(6), name: 'Reviewer', description: '', versions: [{ id: guid(10), name: 'base', status: 'published', agent_type: 'openai' }] };

const json = (body: unknown): Response => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } });

/** The thread's lead (`setLead`, or a meta write naming one): its participant id, `undefined` for none. */
let LEAD: string | undefined;

/** Every `meta` a conversation update sent, as sent. */
const META_WRITES: unknown[] = [];

/** The project's saved teams (`GET agent_teams`). */
const TEAMS = {
  rows: [
    {
      id: guid(3),
      project_id: guid(42),
      name: 'Review crew',
      description: '',
      floor_policy: 'lead',
      lead_position: 2,
      members: [
        { application_id: guid(5), project_id: guid(42), version_id: guid(9), name: 'Coder' },
        { application_id: guid(6), project_id: guid(42), version_id: guid(10), name: 'Reviewer' },
      ],
      created_by: guid(3),
      created_at: '2026-11-20T08:00:00Z',
      updated_at: '2026-11-20T08:00:00Z',
    },
    {
      id: guid(4),
      project_id: guid(42),
      name: 'Mixed crew',
      description: '',
      floor_policy: 'addressed',
      lead_position: null,
      members: [
        { application_id: guid(5), project_id: guid(42), version_id: guid(9), name: 'Coder' },
        { application_id: guid(900), project_id: guid(1), version_id: guid(901), name: 'Public helper' },
      ],
      created_by: guid(3),
      created_at: '2026-11-20T08:00:00Z',
      updated_at: '2026-11-20T08:00:00Z',
    },
  ],
  total: 2,
};

/** The caller's project permissions: the chat folders the shell reads, and listing teams. */
const PERMISSIONS = [...['get', 'create', 'update', 'delete'].map((verb) => ({ name: `models.chat.folders.${verb}`, enabled: true })), { name: 'models.teams.list', enabled: true }];

/** A conversation update's `meta`: kept, and its lead becomes the thread's. */
function metaWritten(body: unknown): Response {
  try {
    const meta = (JSON.parse(typeof body === 'string' ? body : '{}') as { meta?: { floor?: { lead_participant_id?: unknown } } }).meta;
    if (meta !== undefined) {
      META_WRITES.push(meta);
      LEAD = idOrNone(meta.floor?.lead_participant_id);
    }
  } catch {
    // Not JSON: nothing kept.
  }
  return json({ id: guid(77) });
}

/**
 * The conversation the sends created (77), once it has a lead: its two agents and `meta.floor` (ADR-0050 decision 8:
 * a saved team's thread has a lead).
 */
function ledThread(): unknown {
  const agent = (id: string, application: string, name: string, version: string, cloud: boolean) => ({
    id,
    entity_name: 'application',
    entity_meta: { id: application, name, project_id: guid(42) },
    entity_settings: { version_id: version, ...(cloud ? { executor: 'cloud' } : {}) },
  });
  return {
    id: guid(77),
    uuid: 'c0ffee00-0000-4000-8000-000000000077',
    name: 'fix the flaky test',
    meta: { floor: { policy: 'lead', lead_participant_id: LEAD } },
    participants: [{ id: guid(7), entity_name: 'user', entity_meta: { id: guid(3) } }, agent(guid(77), guid(5), 'Coder', guid(9), false), agent(guid(88), guid(6), 'Reviewer', guid(10), reviewerInCloud())],
  };
}

/** Reviewer was added as a cloud agent (a team's members are added on this computer). */
function reviewerInCloud(): boolean {
  return PARTICIPANT_POSTS.flat().some((row) => row.entity_meta?.id === guid(6) && row.entity_settings?.['executor'] === 'cloud');
}

/** The API answers a team thread needs (#3053): the teams, the permission to list them, and the lead's meta write. */
function teamAnswer(method: string, path: string, body: unknown): Response | undefined {
  if (method === 'GET' && path.endsWith(`/elitea_core/agent_teams/prompt_lib/${guid(42)}`)) return json(TEAMS);
  if (method === 'GET' && path.endsWith(`/auth/permissions/prompt_lib/${guid(42)}`)) return json(PERMISSIONS);
  if (method === 'PUT' && path.endsWith(`/elitea_core/conversation/prompt_lib/${guid(42)}/${guid(77)}`)) return metaWritten(body);
  return undefined;
}

/** The API answers several agents in a thread need; `undefined`: the harness's own table answers. */
export function floorAnswer(method: string, path: string, body: unknown): Response | undefined {
  if (method === 'POST' && /\/elitea_core\/participants\//.test(path)) return json(addedParticipants(body));
  const team = teamAnswer(method, path, body);
  if (team !== undefined) return team;
  if (method === 'GET' && path.endsWith(`/elitea_core/application/prompt_lib/${guid(42)}/${guid(6)}`)) return json(REVIEWER);
  if (LEAD !== undefined && method === 'GET' && path.endsWith(`/elitea_core/conversation/prompt_lib/${guid(42)}/${guid(77)}`)) return json(ledThread());
  return undefined;
}

/** `POST participants`' answer: the added participants, in request order, with the ids a thread's `addressed_to` uses. */
function addedParticipants(body: unknown): unknown[] {
  if (typeof body !== 'string') return [];
  try {
    const rows = JSON.parse(body) as AddedRow[];
    PARTICIPANT_POSTS.push(rows);
    return rows.map((row, index) => {
      const key = row.entity_name === 'user' ? 'user' : `${row.entity_name}:${String(row.entity_meta?.id ?? '')}`;
      return { id: PARTICIPANT_IDS[key] ?? guid(100 + index), entity_name: row.entity_name, entity_meta: row.entity_meta ?? {}, entity_settings: row.entity_settings ?? {} };
    });
  } catch {
    return [];
  }
}

/**
 * A message addressed to Coder (local) and Reviewer (cloud), as the host plays it: Coder's turn on this computer, its
 * `done` naming the next agent, then the host starting Reviewer's turn in the cloud (`turn_continued` kind `floor`).
 */
function playFloor(emit: (event: AgentEvent) => void, first: string): void {
  const next = `${first}-floor`;
  const on = (id: string) => (seq: number) => ({ turn_id: id, seq });
  const a = on(first);
  const b = on(next);
  const floor = (position: number, name: string, executor: 'local' | 'cloud') => ({ position, targets: 2, participant_id: position === 0 ? guid(77) : guid(88), agent_name: name, executor });
  const settled = { committed: false, conversation_id: guid(77), message_ids: [], changed_files: 0 };
  emit({ ...a(1), kind: 'status', payload: { phase: 'running', project_instructions: ['AGENTS.md'], floor: floor(0, 'Coder', 'local') } });
  emit({ ...a(2), kind: 'text_delta', payload: { text: 'I fixed the flaky test in src/main.rs.' } });
  emit({ ...a(3), kind: 'done', payload: { ...settled, continuing: true, floor_next: { participant_id: guid(88), agent_name: 'Reviewer', position: 1 } } });
  emit({ ...a(4), kind: 'status', payload: { phase: 'done' } });
  emit({ ...a(5), kind: 'turn_continued', payload: { next_turn_id: next, execution_id: 'exec-floor', continuation_index: 1, kind: 'floor', participant_id: guid(88), agent_name: 'Reviewer', executor: 'cloud' } });
  emit({ ...b(1), kind: 'status', payload: { phase: 'running', floor: floor(1, 'Reviewer', 'cloud') } });
  emit({ ...b(2), kind: 'text_delta', payload: { text: 'Reviewed from the conversation: the fix looks right.' } });
  emit({ ...b(3), kind: 'done', payload: settled });
  emit({ ...b(4), kind: 'status', payload: { phase: 'done' } });
}

/**
 * A message addressed to Coder and Reviewer whose exchange the person stops (ADR-0061 decision 2c): Coder's turn runs
 * with Reviewer still queued (`floor.exchange`) and Coder's live state (`agent_state`); `stopped()` then ends it as the
 * host does after `agent_exchange_stop`: `floor_stopped` `stopped_by_person`, and no turn of Reviewer.
 */
function playExchange(emit: (event: AgentEvent) => void, first: string): { stopped: () => void } {
  const a = (seq: number) => ({ turn_id: first, seq });
  emit({ ...a(1), kind: 'status', payload: { phase: 'running', floor: { position: 0, targets: 2, participant_id: guid(77), agent_name: 'Coder', executor: 'local', exchange: [guid(88)] } } });
  emit({ ...a(2), kind: 'agent_state', payload: { participant_id: guid(77), state: 'working', activity: { tool: 'run_command', tool_kind: 'code_execution', program: 'cargo' } } });
  emit({ ...a(3), kind: 'text_delta', payload: { text: 'Running the tests first.' } });
  return {
    stopped: () => {
      emit({ ...a(4), kind: 'floor_stopped', payload: { code: 'stopped_by_person', message: 'You stopped the exchange.' } });
      emit({ ...a(5), kind: 'agent_state', payload: { participant_id: guid(77), state: 'idle' } });
      emit({ ...a(6), kind: 'status', payload: { phase: 'cancelled' } });
    },
  };
}

/**
 * What `__harness` gains: the adds' bodies, the meta writes, `playFloor()` on the next turn id, `playExchange()` and
 * `stopExchange()` (ADR-0061), and `setLead(id)` (the thread's lead from now on).
 */
export function floorHarness(
  emit: (event: AgentEvent) => void,
  turnId: () => string,
): { participantPosts: AddedRow[][]; metaWrites: unknown[]; playFloor: () => void; playExchange: () => void; stopExchange: () => void; setLead: (participantId: string) => void } {
  let exchange: { stopped: () => void } | undefined;
  // A new harness starts with no lead, no adds and no writes: nothing carries over from an earlier one in the same page (#1932).
  LEAD = undefined;
  PARTICIPANT_POSTS.length = 0;
  META_WRITES.length = 0;
  return {
    participantPosts: PARTICIPANT_POSTS,
    metaWrites: META_WRITES,
    playFloor: () => playFloor(emit, turnId()),
    playExchange: () => {
      exchange = playExchange(emit, turnId());
    },
    stopExchange: () => exchange?.stopped(),
    setLead: (participantId) => {
      LEAD = participantId;
    },
  };
}
