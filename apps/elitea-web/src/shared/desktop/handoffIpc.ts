/**
 * The typed client for the desktop host's cloud handoff IPC (IPC.md, "Cloud
 * handoff"; ADR-0034): `handoff_*` commands and the `handoff://event`
 * progress channel. Wire shapes are the host's (snake_case) and are not
 * renamed here. Failures reject with a `HandoffIpcError`: the host's
 * `{code, message, details}`, where `details` carries the secret findings
 * (`secret_found`, `include_confirm_required`), the cap breakdown (`handoff_too_large`) or the quota figures.
 */
import type { WorkspaceHandoffContinued, WorkspaceHandoffState } from '@/shared/api/generated/model';

import type { HostInvoke } from './hostBridge';
import { tauriListen, WorkspaceIpcError, type ChangedFile, type ListenFn, type TauriEventInternals } from './workspaceIpc';
import { wireId, type ProjectId } from '@elitea/client-core/ids';

/**
 * Why a path is not sent: the platform's or the project's exclusions, the
 * person's own folder patterns, `.eliteaignore`, the organisation's hard
 * deny list, left on the laptop for this send, or not a regular file.
 */
export type ExcludeReason = 'platform' | 'project' | 'user' | 'eliteaignore' | 'path_deny' | 'leave_on_laptop' | 'not_a_file';

export interface ExcludedPath {
  path: string;
  reason: ExcludeReason;
  tracked: boolean;
  /** The policy allows including it and it is not `path_deny`, left on the laptop or not a file. */
  includable: boolean;
}

/** An excluded path the folder's settings include: it is sent. */
export interface IncludedPath {
  path: string;
  reason: ExcludeReason;
}

/** An environment variable the desktop could send: its name and how long its value is. The value never reaches the UI. */
export interface EnvVar {
  name: string;
  length: number;
}

/** The effective handoff policy (the server's, or the ADR's defaults when the server has no policy route). */
export interface HandoffPolicy {
  /** `defaults`: the server did not answer the policy route (an older server); the ADR's defaults are shown. */
  source: 'server' | 'defaults';
  exclusions: { platform: string[]; project: string[]; user: string[]; path_deny: string[] };
  allow_user_include: boolean;
  env_harvest: boolean;
  env_limits: { max_vars: number; max_bytes: number };
  limits: { max_segment_bytes: number; max_file_bytes: number; max_files: number; max_unpacked_bytes: number; project_workspace_bytes_left: number | null };
}

/** One folder's own handoff settings, kept in the app data (never in the folder). */
export interface FolderHandoffSettings {
  /** Matched at any depth; a leading `/` anchors at the top. */
  exclude_patterns: string[];
  /** An exact path, or a pattern anchored at the top. */
  include: string[];
  /** Variable NAMES only; values are read again at send and never stored. */
  env_names: string[];
}

/** `handoff_settings_get` / `handoff_settings_set`. */
export interface HandoffSettingsAnswer {
  settings: FolderHandoffSettings;
  policy: HandoffPolicy;
  env_offered: EnvVar[];
  /** The login shell could not be read (failed or timed out): nothing is offered. */
  env_notice: string | null;
}

/** The env harvest part of a preview; `null` on the preview when the policy has no env harvest. */
export interface PreviewEnv {
  offered: EnvVar[];
  /** The names in the folder's settings. */
  selected: string[];
  /** Selected, but not in the environment now. */
  missing: string[];
  vars: number;
  bytes: number;
  over_limit: boolean;
  /** The login shell could not be read (failed or timed out): nothing is offered. */
  notice: string | null;
}

/** A credential-shaped line. Never the matched text. */
export interface SecretFinding {
  path: string;
  line: number;
  rule: string;
}

interface CapViolation {
  /** Which cap: a segment, a file, the file count or the unpacked tree. */
  cap: string;
  limit: number;
  actual: number;
  path: string | null;
}

export interface CapsBreakdown {
  violations: CapViolation[];
  largest: { path: string; bytes: number }[];
}

/** `handoff_preview`: what a send would transfer; nothing is sent. */
export interface HandoffPreview {
  files: number;
  bytes: number;
  unpacked_bytes: number;
  excluded: ExcludedPath[];
  /** Sent because the folder's settings include them. */
  included: IncludedPath[];
  /** Outside included files: they block the send. */
  findings: SecretFinding[];
  /** In included files: warnings; the send needs `confirm_includes`. */
  include_findings: SecretFinding[];
  has_upstream: boolean;
  /** From the policy route; `null` when the server has none. */
  project_workspace_bytes_left: number | null;
  caps: CapsBreakdown;
  /** The folder is not a repository: a shadow git directory in the app data is used. */
  shadow: boolean;
  policy: HandoffPolicy;
  /** `null` when the policy has no env harvest. */
  env: PreviewEnv | null;
  /** The thread's own turn runs here: Send stops it at its next step and the cloud continues it (ADR-0045 decision 8). */
  running_turn?: boolean;
}

type HandoffPhase = 'stopping' | 'snapshot' | 'scan' | 'bundle' | 'begin' | 'upload' | 'publish' | 'complete' | 'cancelled' | 'error';

export interface HandoffEvent {
  conversation_uuid: string;
  phase: HandoffPhase;
  done: number;
  total: number;
  message: string | null;
}

export type HandoffEventHandler = (event: HandoffEvent) => void;

export interface HandoffSent {
  handoff_id: string;
  state: string;
  epoch: number;
  files: number;
  excluded: number;
  included: number;
  env_vars: number;
  /** The send stopped the thread's running turn first (ADR-0045 decision 8). */
  stopped_turn?: boolean;
  /** The cloud went on with the stopped turn at once: `complete`'s `continued`, relayed as the server sent it. */
  continued?: WorkspaceHandoffContinued | null;
  /** The server refused the turn's grant: the thread waits in the cloud for the next message. What to tell the person. */
  continue_refused?: string | null;
  /** This computer takes the thread back by itself when its cloud run completes. */
  take_back_when_done?: boolean;
}

export type HandoffExecutor = 'local' | 'cloud' | 'returning';

/** The server's banner state (contract 2.9) plus what the host adds. */
export interface HandoffStatus {
  /** `LOCAL`, `HANDING_OFF`, `CLOUD_IDLE`, `CLOUD_RUNNING` or `RECLAIMING`. */
  state: string;
  epoch: number;
  executor: HandoffExecutor;
  read_only: boolean;
  /** This desktop holds the record of the send; a take back is possible only here. */
  sent_from_here: boolean;
  reclaim_pending?: boolean;
  handoff_id?: string;
  device_name?: string;
  history_mode?: string;
  has_upstream?: boolean;
  cloud_sha?: string | null;
  updated_at?: string;
  delete_after?: string | null;
  workspace_bytes?: number;
  /** The server keeps the cloud turns after a take back up to turn k (until `delete_after`). */
  rest_pending?: boolean;
  /** How many of those turns this desktop can still take back ("Take back the remaining turns"); 0 when none. */
  rest_turns?: number;
  /** Sent with "Take back when done" (ADR-0045 decision 8): the owner's desktop takes it back when its cloud run completes. */
  take_back_when_done?: boolean;
  /** The last finished cloud run of the handoff, relayed from the state view. */
  last_cloud_run?: WorkspaceHandoffState['last_cloud_run'];
}

/** `handoff_reclaim`: `RECLAIMING`, or `CLOUD_RUNNING` with `reclaim_pending` while a cloud turn runs. */
export interface ReclaimAnswer {
  state: string;
  epoch: number;
  reclaim_pending?: boolean;
  cloud_sha?: string | null;
}

/** `apply_with_markers` is offered for `conflicts` only, `apply` for `fast_path` and `clean_merge`. */
export type TakeBackMode = 'apply' | 'apply_with_markers' | 'worktree' | 'discard';

/** `fast_path`: the folder is as sent; `clean_merge`: both sides changed other lines or files; `conflicts`: the same lines. */
type TakeBackOutcome = 'fast_path' | 'clean_merge' | 'conflicts' | 'error';

export type SkipReason = 'excluded' | 'path_deny' | 'too_large' | 'binary_conflict' | 'not_a_file' | 'outside_folder';

/** A path the take back writes or deletes; a rename names its old path. */
export interface TakeBackChangedPath {
  path: string;
  change: 'added' | 'modified' | 'deleted' | 'renamed';
  from: string | null;
}

/** A path the take back never writes or deletes, and why. */
export interface SkippedPath {
  path: string;
  reason: SkipReason;
}

/** The shared apply engine's outcome (the client contract of issue #1187). */
export interface ApplyOutcome {
  outcome: TakeBackOutcome;
  /** `false` for a preflight. */
  applied: boolean;
  /** What applying writes or deletes (for `conflicts`: what applying with markers would). */
  changed_paths: TakeBackChangedPath[];
  conflict_paths: string[];
  /** Excluded and denied paths, symlinks, submodules, binary conflicts: never written or deleted. */
  skipped_paths: SkippedPath[];
  base: string;
  /** `null` for `conflicts`. */
  result_tree: string | null;
}

export interface Preflight extends ApplyOutcome {
  preflight_id: string;
  cloud_turns: number;
  /** The cloud turns this preflight takes back (1-based; the latest unless one was picked). */
  up_to_turn: number;
  /** The turns an earlier take back already took back: 0, or `k` when this takes back the remaining turns `k+1..up_to_turn`. */
  from_turn?: number;
  /** What `handoff_apply` accepts for this outcome. */
  modes: TakeBackMode[];
  /** Per-file diffs of what the take back writes (text files only, 256 KiB of diff text at most). */
  files: HandoffChangedFile[];
  diffs_truncated: boolean;
}

/** A file the take back writes; the shape of the Workspace view's changed file. */
export type HandoffChangedFile = Omit<ChangedFile, 'status'> & { status: 'added' | 'modified' | 'deleted' };

export interface ApplyResult {
  applied: boolean;
  outcome: 'applied' | 'applied_with_markers' | 'worktree' | 'discarded';
  /** The engine's outcome of the apply (`applied` set when files were written). */
  report: ApplyOutcome;
  /** `handoff_undo` restores it; `null` when the folder was not written. */
  checkpoint_id: string | null;
  worktree_path: string | null;
  branch: string | null;
  /** The cloud turns added to the thread's history here: turns 1..`up_to_turn` only. */
  imported_turns: number;
  /** The cloud turns after `up_to_turn`: not taken back and not local history (they go with the cloud copy). */
  turns_not_taken: number;
  /** The local branch that keeps the commits of the turns not taken back; `null` when every turn was. */
  rest_branch: string | null;
  /** The release was acknowledged; `false`: kept and sent again with the next status. */
  released: boolean;
  /**
   * The server refused the release for good (`handoff_erased`: the cloud copy was erased meanwhile;
   * `stale_epoch`, `handoff_not_found`). Not sent again; the thread follows the server's state.
   */
  release_refused?: string | null;
  /** The folder's excluded files (`.env`, keys) copied into a worktree. */
  copied: string[];
}

export class HandoffIpcError extends WorkspaceIpcError {
  readonly details: unknown;

  constructor(code: string, message: string, details: unknown = null) {
    super(code, message);
    this.name = 'HandoffIpcError';
    this.details = details;
  }
}

export function toHandoffIpcError(error: unknown): HandoffIpcError {
  if (error instanceof HandoffIpcError) return error;
  if (typeof error === 'object' && error !== null) {
    const { code, message, details } = error as { code?: unknown; message?: unknown; details?: unknown };
    if (typeof code === 'string' && typeof message === 'string') return new HandoffIpcError(code, message, details ?? null);
  }
  if (typeof error === 'string') return new HandoffIpcError('unknown', error);
  return new HandoffIpcError('unknown', error instanceof Error ? error.message : 'Something went wrong.');
}

export interface HandoffIpc {
  /** The device policy allows a send (`local_work.allowed` and `local_work.cloud_handoff`); the Send button is shown only then. */
  allowed(): Promise<boolean>;
  /** What a send would transfer. `leaveOnLaptop` paths are left out of it. */
  preview(workspaceId: string, conversationUuid: string, leaveOnLaptop?: readonly string[]): Promise<HandoffPreview>;
  /** `confirmIncludes`: included files' findings confirmed. `takeBackWhenDone` (absent: on while its turn runs); `title`: for its notice. */
  send(
    workspaceId: string,
    conversationUuid: string,
    leaveOnLaptop: readonly string[],
    options?: { confirmIncludes?: boolean; takeBackWhenDone?: boolean; title?: string },
  ): Promise<HandoffSent>;
  /** Stop a running send; the thread is `LOCAL` again and the send rejects `handoff_cancelled`. */
  cancel(conversationUuid: string): Promise<{ cancelled: boolean }>;
  /** `projectId`: for a thread this desktop holds no record of. */
  status(conversationUuid: string, projectId?: ProjectId): Promise<HandoffStatus>;
  /** Many threads at once (the sidebar), by UUID; from the host's records. */
  statusMany(conversationUuids: readonly string[]): Promise<Record<string, HandoffStatus>>;
  settingsGet(workspaceId: string): Promise<HandoffSettingsAnswer>;
  /** Rejects `invalid_request` for a bad pattern, an include that escapes the folder, or a bad env name. */
  settingsSet(workspaceId: string, settings: FolderHandoffSettings): Promise<HandoffSettingsAnswer>;
  /** `rest`: the remaining turns after a take back up to turn k (`handoff_status`'s `rest_turns`). */
  reclaim(conversationUuid: string, options?: { rest?: boolean }): Promise<ReclaimAnswer>;
  /** `upToTurn`: take back the cloud turns up to this one (1-based); the latest when left out. */
  preflight(conversationUuid: string, upToTurn?: number): Promise<Preflight>;
  /** `upToTurn`, when given, must be the preflight's (`invalid_request` otherwise). */
  apply(preflightId: string, mode: TakeBackMode, upToTurn?: number): Promise<ApplyResult>;
  /** Restore the folder to before a take back. */
  undo(checkpointId: string): Promise<{ restored: string[] }>;
  /** Erase the cloud copy; the local folder is kept. */
  erase(conversationUuid: string, projectId?: ProjectId): Promise<unknown>;
  /** A `run_finished` notification arrived: the host takes back a thread sent with "Take back when done" (fire and forget). */
  runFinished(conversationUuid: string, origin: string | undefined, outcome: string | undefined): Promise<void>;
  /** Subscribe to `handoff://event`; resolves once the subscription is live, with its unsubscribe. */
  onEvent(handler: HandoffEventHandler): Promise<() => void>;
}

export const HANDOFF_EVENT_CHANNEL = 'handoff://event';

/** `local_work.allowed && local_work.cloud_handoff` of the stored `native_client_policy`. */
export function handoffAllowedBy(policy: Record<string, unknown> | null): boolean {
  const section = policy?.['local_work'];
  if (typeof section !== 'object' || section === null) return false;
  const { allowed, cloud_handoff: cloudHandoff } = section as Record<string, unknown>;
  return allowed === true && cloudHandoff === true;
}

export function createHandoffIpc(hostInvoke: HostInvoke, listen: ListenFn): HandoffIpc {
  const invoke = <T>(command: string, args?: Record<string, unknown>): Promise<T> =>
    (args === undefined ? hostInvoke<T>(command) : hostInvoke<T>(command, args)).catch((error: unknown) => {
      throw toHandoffIpcError(error);
    });
  const withProject = (uuid: string, projectId: ProjectId | undefined): Record<string, unknown> =>
    projectId === undefined ? { conversation_uuid: uuid } : { conversation_uuid: uuid, project_id: wireId(projectId) };
  return {
    allowed: async () => handoffAllowedBy((await invoke<{ policy: Record<string, unknown> | null }>('host_state')).policy),
    preview: (workspaceId, uuid, leave) =>
      invoke<HandoffPreview>('handoff_preview', {
        workspace_id: workspaceId,
        conversation_uuid: uuid,
        ...(leave === undefined || leave.length === 0 ? {} : { leave_on_laptop: [...leave] }),
      }),
    send: (workspaceId, uuid, leave, options) =>
      invoke<HandoffSent>('handoff_send', {
        workspace_id: workspaceId,
        conversation_uuid: uuid,
        leave_on_laptop: [...leave],
        ...(options?.confirmIncludes === true ? { confirm_includes: true } : {}),
        ...(options?.takeBackWhenDone === undefined ? {} : { take_back_when_done: options.takeBackWhenDone }),
        ...(options?.title === undefined || options.title === '' ? {} : { title: options.title }),
      }),
    cancel: (uuid) => invoke<{ cancelled: boolean }>('handoff_cancel', { conversation_uuid: uuid }),
    status: (uuid, projectId) => invoke<HandoffStatus>('handoff_status', withProject(uuid, projectId)),
    statusMany: async (uuids) =>
      uuids.length === 0
        ? {}
        : (await invoke<{ statuses: Record<string, HandoffStatus> }>('handoff_status_many', { conversation_uuids: [...uuids] })).statuses,
    settingsGet: (workspaceId) => invoke<HandoffSettingsAnswer>('handoff_settings_get', { workspace_id: workspaceId }),
    settingsSet: (workspaceId, settings) => invoke<HandoffSettingsAnswer>('handoff_settings_set', { workspace_id: workspaceId, settings }),
    reclaim: (uuid, options) =>
      invoke<ReclaimAnswer>('handoff_reclaim', options?.rest === true ? { conversation_uuid: uuid, rest: true } : { conversation_uuid: uuid }),
    preflight: (uuid, upToTurn) =>
      invoke<Preflight>('handoff_preflight', upToTurn === undefined ? { conversation_uuid: uuid } : { conversation_uuid: uuid, up_to_turn: upToTurn }),
    apply: (preflightId, mode, upToTurn) =>
      invoke<ApplyResult>('handoff_apply', upToTurn === undefined ? { preflight_id: preflightId, mode } : { preflight_id: preflightId, mode, up_to_turn: upToTurn }),
    undo: (checkpointId) => invoke<{ restored: string[] }>('handoff_undo', { checkpoint_id: checkpointId }),
    erase: (uuid, projectId) => invoke<unknown>('handoff_erase', withProject(uuid, projectId)),
    runFinished: (uuid, origin, outcome) =>
      invoke<void>('handoff_run_finished', { conversation_uuid: uuid, ...(origin === undefined ? {} : { origin }), ...(outcome === undefined ? {} : { outcome }) }),
    onEvent: (handler) => listen(HANDOFF_EVENT_CHANNEL, (payload) => handler(payload as HandoffEvent)),
  };
}

/** The real client, or `undefined` outside the Tauri webview. */
export function tauriHandoffIpc(): HandoffIpc | undefined {
  const internals = (globalThis as { __TAURI_INTERNALS__?: Partial<TauriEventInternals> }).__TAURI_INTERNALS__;
  if (internals?.invoke === undefined || internals.transformCallback === undefined) return undefined;
  const bound: TauriEventInternals = {
    invoke: internals.invoke.bind(internals),
    transformCallback: internals.transformCallback.bind(internals),
  };
  return createHandoffIpc(bound.invoke, tauriListen(bound));
}
