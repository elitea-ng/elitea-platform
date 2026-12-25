/**
 * What `agent_turn_start` carries, and the desktop composer's "/" menu as
 * the host lists it (IPC.md "Custom commands", issue 1232): the project
 * skill and custom command picks, a `commands_list` row. Wire shapes are
 * the host's (snake_case).
 */
import type { TurnModelChoice } from './turnModel';
import type { UnattendedGrant } from './unattendedIpc';
import { parseObjectId, type AgentId, type ProjectId, type VersionId } from '@elitea/client-core/ids';

/**
 * How a turn's tool calls are approved: as the rules say (Act), read-only until the plan is accepted (Plan), or
 * without questions (Bypass), or without questions including those after reading outside content (Full auto, issue
 * 3079; chosen per thread, never a default).
 */
export type TurnMode = 'act' | 'plan' | 'bypass' | 'full_auto';

/**
 * What a send starts a turn in: a mode, or a mode with the "Run to completion" grant (ADR-0045; checked, without a
 * `grant_id`). The grant does not change the mode: it does not bypass the approval rules.
 */
export type TurnModeChoice = TurnMode | { mode: TurnMode; grant: UnattendedGrant };

export interface TurnStartRequest {
  workspace_id: string;
  project_id: ProjectId;
  conversation_id: string;
  application_id: AgentId;
  version_id: VersionId;
  prompt: string;
  plan_mode: boolean;
  /** Bypass mode (IPC.md "Bypass mode"): every local tool call that would be asked runs without the question. Never with `plan_mode`. */
  bypass_approvals?: boolean;
  /** Full auto (IPC.md "Full auto"): Bypass that also answers the trusted folder's taint gate, except a hard-deny list. Implies bypass; never with `plan_mode`; refused with `full_auto_forbidden` when the policy forbids it. */
  full_auto?: boolean;
  /** Run to completion (ADR-0045): the grant, with a new `grant_id` per chain. It does not imply bypass; never with `plan_mode`. */
  unattended?: UnattendedGrant;
  /** Workspace-relative paths the person referenced with "@" (a folder ends with `/`); the host checks them and lists them under the prompt. */
  mentions: string[];
  /**
   * The skills the person picked with "/": the agent version's by name (resolved against the version), the project's
   * as `{source: "project", id}` (read by the host itself); applied to this turn.
   */
  skills: (string | ProjectSkillPick)[];
  /** `/compact`: the host compacts the conversation's context at the turn's first model call (IPC.md "Context window"). */
  compact?: boolean;
  /** Another chat model of the project for this turn and the thread's next ones (IPC.md "Model per turn"). */
  model?: TurnModelChoice | undefined;
  /**
   * The model the person chose for each agent of the thread (IPC.md "Model per agent", #3145), by application id: the
   * started agent runs on its entry when `model` is absent, and so does a later local agent of the message.
   */
  agent_models?: { application_id: AgentId; name: string; reasoning_effort?: TurnModelChoice['reasoning_effort'] }[] | undefined;
  /** A custom command the person picked with "/": the host reads and expands its file itself, and records the prompt as `/<name> <arguments>`. */
  command?: TurnCommand | undefined;
  /** Images attached to the message (IPC.md "Image input"), by the tokens `attachment_add` / `attachment_add_bytes` answered; at most five. */
  images?: TurnImagePick[] | undefined;
  /**
   * Several agents in one thread (ADR-0050 decision 7f): the agent participants the message addresses ("@Name"), in the
   * order the text names them (client-core `addressedTo`). Main routes the message by them; the host starts each next
   * agent itself (`turn_continued` kind `floor`). Absent or empty: the composer's agent answers.
   */
  addressed_to?: number[] | undefined;
  /**
   * The agent participant meant to answer (#1927), in a thread of several agents: the host answers on it when it is a
   * participant of `application_id` on `version_id` (or unpinned), not on another participant of the same version.
   */
  participant_id?: number | undefined;
  /** The answering agent is a cloud agent of the thread (participant `executor: cloud`): text only, never the workspace. */
  cloud_agent?: boolean | undefined;
  /**
   * The message's client id (#3077, a UUID kept until the message is sent): the host starts one turn per id in the
   * workspace, so a second call with it (Enter pressed again, a double IPC call) answers the first call's turn.
   */
  submit_id?: string | undefined;
}

/** `agent_turn_start.images[]`: where the image came from, and its token. */
export interface TurnImagePick {
  source: 'clipboard' | 'file';
  token: string;
}

/** The most images one message carries (the host enforces it too). */
export const MAX_TURN_IMAGES = 5;

/** `attachment_add` / `attachment_add_bytes`' answer: an image the host holds for the next turn of the workspace. */
export interface AttachedImage {
  token: string;
  name: string;
  mime: string;
  /** Size after the host's shrinking. */
  bytes: number;
  width: number;
  height: number;
  /** `data:image/jpeg;base64,…`, a small preview (absent when it could not be made). */
  thumbnail: string | null;
}

/** What a recorded turn keeps of an attached image (`thread_history`): never the image, a thumbnail. */
export interface StoredImage {
  name: string;
  mime: string;
  bytes: number;
  thumbnail: string | null;
}

/** A project skill picked in the "/" menu, by its id only. */
interface ProjectSkillPick {
  source: 'project';
  id: string;
}

/** `agent_turn_start.command`: the command's name as `commands_list` gave it, and what follows it in the message. */
export interface TurnCommand {
  name: string;
  arguments: string;
}

/** One row of `commands_list`: a custom "/" command of the workspace (`.elitea/commands`, `.claude/commands`) or of the person's own folder. */
export interface CustomCommand {
  /** `name`, or `folder:name` for a file in a sub-folder. */
  name: string;
  description: string | null;
  argument_hint: string | null;
  source: 'workspace' | 'user';
  /** Workspace-relative, or relative to the person's folder. */
  path: string;
  /** What the file asks for that the host ignores (`allowed-tools`, `model`, `! shell lines`, `@ file includes`). */
  ignored: string[];
}

/** The all-zero GUID: it means "no object" and is never sent. */
const NIL_GUID = '00000000-0000-0000-0000-000000000000';

/**
 * The request as the host reads it: a model choice or a project skill pick that holds an id from before contract 2.0 (a
 * number, text that is not a GUID, or the all-zero GUID) is dropped, not sent. The host refuses a start that carries one, so a value kept
 * by an older version must never reach it. By-name skills and the other fields stay as they are.
 */
export function withReadableIds(request: TurnStartRequest): TurnStartRequest {
  const { agent_models: models, ...rest } = request;
  const readableId = (value: unknown): string | null => {
    const id = parseObjectId(value);
    return id === NIL_GUID ? null : id;
  };
  const skills = request.skills.flatMap((pick): (string | ProjectSkillPick)[] => {
    if (typeof pick === 'string') return [pick];
    const id = readableId(pick.id);
    return id === null ? [] : [{ ...pick, id }];
  });
  const readable = (models ?? []).flatMap((entry) => {
    const id = readableId(entry.application_id);
    return id === null ? [] : [{ ...entry, application_id: id }];
  });
  return { ...rest, skills, ...(readable.length === 0 ? {} : { agent_models: readable }) };
}
