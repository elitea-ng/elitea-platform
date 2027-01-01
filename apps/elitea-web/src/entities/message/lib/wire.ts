import type { ProjectId } from '@elitea/client-core/ids';
/**
 * Wire shapes this slice's normalisers accept — a persisted `message_group`
 * DB row plus the sibling `users`/`participants` context arrays
 * `convertToUserQuestion`/`convertToAIAnswer` receive as separate
 * parameters. No OpenAPI schema exists for this resource (see
 * model/types.ts's docblock), so every field below is evidenced directly
 * from apps/elitea-ui/src/common/convertChatConversationMessages.js:35-313
 * (line ranges noted per interface) rather than a generated zod file.
 *
 * Two fields the source destructures UNGUARDED off an object that could in
 * principle be absent (`message_group.meta` at line 45; `foundUser.meta`/
 * `.entity_meta` at lines 68 and 72) are modelled here as optional and read
 * with `?.` in lib/normalise.ts — a deliberate, disclosed hardening (no
 * schema exists to confirm those are ever guaranteed non-null) rather than
 * a literal transcription of the source's latent null-deref risk.
 */

/** `message_group.message_items[]` entries (lines 39, 115, 291, 299). */
export interface MessageItemWire {
  readonly id: string;
  /** The place of the item in its message. */
  readonly order_index?: number;
  readonly item_details?: { readonly content?: string };
}

/**
 * A `users` array entry (lines 47, 53-62, 67-68, 72). `id` is the
 * id of the participant in this conversation (a GUID).
 */
export interface MessageAuthorWire {
  readonly id: string;
  /** `restored_from_backup`: a writer a restore made from a name in the file, with no account behind it. */
  readonly meta?: { readonly user_name?: string; readonly user_avatar?: string; readonly restored_from_backup?: boolean };
  readonly entity_meta?: { readonly email?: string; readonly id?: string };
}

/**
 * A `participants` array entry (lines 48, 74-78, 128-129, 205).
 *
 * `entity_meta` carries the AUTH USER id (`entity_meta.id`), which is a
 * different id from `id` (the participant's own). It is declared
 * here because the conversation-details payload serves it on every
 * participant and this app already relies on that: `convertMessagesToChatHistory`
 * and `useSyncChatMessage`'s `filterUserParticipants` both hand the SAME
 * participant objects to `normaliseUserMessage` as its `users:
 * MessageAuthorWire[]` argument, whose `userOptionalFields` reads
 * `entity_meta.id` off them. Same optionality
 * as `MessageAuthorWire` above, for the same reason.
 */
export interface MessageParticipantWire {
  readonly id: string;
  readonly entity_name?: string;
  readonly meta?: {
    readonly tools?: readonly MessageParticipantToolWire[];
    readonly user_name?: string;
    readonly user_avatar?: string;
    readonly restored_from_backup?: boolean;
    readonly name?: string;
    readonly icon_meta?: unknown;
  };
  readonly entity_meta?: { readonly email?: string; readonly id?: string; readonly name?: string; readonly model_name?: string };
  /** The agent version's icon (`{url, name}`), copied when the agent was added. */
  readonly entity_settings?: { readonly icon_meta?: unknown };
  /** Client contract 1.38: `human`, `agent`, `ephemeral_agent` or `system`; absent for an attachment. */
  readonly kind?: string;
  /** Client contract 1.38: the persona of the agent version the conversation runs (ADR-0050). */
  readonly persona?: {
    readonly display_name?: string;
    readonly pronouns?: string;
    readonly role?: string;
    /** Client contract 1.49 (ADR-0050 decision 6, #1881): the version's avatar pack; read through `avatarPackOf`. */
    readonly avatar_pack_v1?: unknown;
    /** Deprecated: where a 1.46 to 1.48 server sent the pack; read only when `avatar_pack_v1` is absent. */
    readonly avatar_pack?: unknown;
  };
}

/** `foundParticipant.meta.tools[]` (line 205). */
export interface MessageParticipantToolWire {
  readonly name?: string;
  readonly toolkit_name?: string;
  readonly type?: string;
}

/** A `thinking_steps[]` entry (lines 152-190). */
export interface ThinkingStepWire {
  readonly text?: string;
  /**
   * Set ONLY when this step was rebuilt from a persisted
   * `chat_message_trace_step` row (#951 — `lib/traceSteps.ts`). The heavy
   * columns are detail-only, so a restored step carries its row identity and
   * the modal fetches `text`/`thinking` on open. A live step never has it.
   */
  readonly trace_step_id?: string;
  readonly trace_message_group_id?: string;
  readonly has_thinking?: boolean;
  readonly thinking?: unknown;
  readonly message?: {
    readonly id?: string;
    readonly response_metadata?: {
      readonly model_name?: string;
      readonly tool_name?: string;
      readonly metadata?: Readonly<Record<string, unknown>>;
    };
  };
  readonly metadata?: Readonly<Record<string, unknown>>;
  readonly parent_agent_name?: string;
  /**
   * A restored step's owner, as its row stored it (`lib/traceSteps.ts`): the
   * call id and path its sub-agent or Parallel-member tier is keyed by, so
   * the step lands in the same tier as that owner's other steps.
   */
  readonly parent_agent_call_id?: string;
  readonly parent_agent_path?: unknown;
  readonly timestamp_start?: string;
  readonly timestamp_finish?: string;
  readonly is_error?: boolean;
  readonly status?: string;
}

/** A `tool_calls` entry (lines 192-246). */
export interface ToolCallStepWire {
  readonly tool_name?: string;
  /** See `ThinkingStepWire.trace_step_id` — the same restored-row identity. */
  readonly trace_step_id?: string;
  readonly trace_message_group_id?: string;
  readonly name?: string;
  readonly toolkit_name?: string;
  readonly toolkit_type?: string;
  readonly tool_meta?: {
    readonly name?: string;
    readonly model_name?: string;
    readonly display_name?: string;
    readonly display_target?: string;
    readonly loaded_skill?: string;
    readonly agent_type?: string;
    readonly icon_meta?: unknown;
    readonly metadata?: {
      /** Main projects this inert proof. The UI parses its exact versioned shape. */
      readonly code_debug_v1?: unknown;
      readonly code_lifecycle_v1?: unknown;
      readonly code_result_v1?: unknown;
      readonly pipeline_node_v1?: unknown;
      readonly fanout_summary_v1?: unknown;
      readonly pipeline_state_v1?: unknown;
      readonly node_type?: string;
      readonly language?: string;
      readonly toolkit_name?: string;
      readonly toolkit_type?: string;
      readonly display_name?: string;
      readonly agent_type?: string;
      readonly fanout_v1?: unknown;
    };
  };
  readonly metadata?: {
    /** Main projects the same proof in both metadata copies. */
    readonly code_debug_v1?: unknown;
    readonly code_lifecycle_v1?: unknown;
    readonly code_result_v1?: unknown;
    readonly pipeline_node_v1?: unknown;
    readonly fanout_summary_v1?: unknown;
    readonly pipeline_state_v1?: unknown;
    readonly node_type?: string;
    readonly language?: string;
    readonly original_name?: string;
    readonly checkpoint_ns?: string;
    readonly toolkit_type?: string;
    readonly agent_type?: string;
    readonly fanout_v1?: unknown;
    readonly parent_agent_name?: string;
    readonly parent_agent_call_id?: string;
    /** The Worker's ancestry overlay (`[{name, call_id, sibling_ordinal?}]`, ≤3 tiers); read defensively. */
    readonly parent_agent_path?: unknown;
    readonly sibling_ordinal?: unknown;
    readonly mcp_server_url?: string;
    readonly langgraph_node?: string;
    readonly status?: string;
  };
  readonly node_type?: string;
  readonly language?: string;
  readonly tool_run_id?: string;
  readonly tool_inputs?: unknown;
  readonly tool_output?: unknown;
  readonly timestamp_start?: string;
  readonly timestamp_finish?: string;
  readonly content?: string;
  readonly error?: unknown;
  readonly is_error?: boolean;
  readonly finish_reason?: string;
  readonly status?: string;
  /** Present on a call that paused for the user (native runtime contract 1.2). */
  readonly pause?: unknown;
}

/** Untrusted cross-project skill script provenance emitted on `sensitive_tool` HITL pauses. */
export interface SkillScriptConfirmationDetail {
  readonly skill_name?: string;
  readonly publisher_project_id?: ProjectId;
  readonly script_path?: string;
  readonly script_sha256?: string | null;
  readonly input_artifacts?: readonly string[];
}

/** Raw persisted HITL interrupt dict (chat.helpers.js:85-105). */
export interface HitlInterruptRawWire {
  readonly message?: string;
  readonly node_name?: string;
  readonly available_actions?: readonly string[];
  readonly routes?: unknown;
  readonly edit_state_key?: string;
  readonly guardrail_type?: string;
  readonly tool_name?: string;
  readonly toolkit_name?: string;
  readonly toolkit_type?: string;
  readonly action_label?: string;
  readonly tool_args?: unknown;
  readonly policy_message?: string;
  readonly resolved_target?: string;
  readonly tool_call_id?: string;
  readonly child_thread_id?: string;
  readonly parent_agent_name?: string;
  readonly thread_id?: string;
  readonly skill_script_confirmation?: unknown;
}

/** `message_group.meta` (lines 45, 121, 131-139, 271-275). */
export interface MessageGroupMetaWire {
  /** Set on every message a project restore wrote (issue 3920): closed history. */
  readonly restored_from_backup?: boolean;
  readonly node_recovery_required_v1?: unknown;
  readonly execution_generation?: string;
  readonly pipeline_static_v1?: unknown;
  readonly pipeline_static_tools_v1?: unknown;
  readonly is_pipeline?: boolean;
  readonly pipeline_state_v1?: unknown;
  readonly pipeline_nodes_v1?: unknown;
  /** What the turn was configured with but could not serve (worker `skipped_capabilities`); see `features/chat-messages/lib/skippedCapabilities`. */
  readonly skipped_capabilities?: unknown;
  /** The grounding indicator of a citing agent's answer (worker `grounding`); see `features/chat-messages/lib/grounding`. */
  readonly grounding?: unknown;
  /** Client contract 1.121: the skills the run applied to the answer (`MessageInvokedSkill`); see `features/chat-messages/lib/appliedSkills`. */
  readonly invoked_skills?: unknown;
  /** Client contract 1.48: the cloud answer's temporary sub-agents (`@elitea/client-core/stream` `parseSubAgentLanes`). */
  readonly subagents_v1?: unknown;
  /** Client contract 1.60: the answer's refused or narrowed delegations (`@elitea/client-core/stream` `parseDelegationNotices`). */
  readonly delegation_notices_v1?: unknown;
  readonly interaction_uuid?: string;
  readonly references?: unknown;
  readonly is_error?: boolean;
  readonly error?: unknown;
  readonly error_code?: string;
  /** The run cap a CAP_REACHED response stopped at (`cap_reached_presentation.go`). */
  readonly cap?: string;
  readonly thinking_steps?: readonly ThinkingStepWire[];
  readonly tool_calls?: Readonly<Record<string, ToolCallStepWire>> | readonly ToolCallStepWire[];
  readonly first_tool_timestamp_start?: string;
  readonly context?: { readonly included?: boolean };
  readonly hitl_interrupt?: HitlInterruptRawWire;
  readonly hitl_interrupts?: readonly HitlInterruptRawWire[];
  /** The parked terminal frame's pending list (fan-out contract v1.1 §8): the response waits on per-interrupt cards. */
  readonly fanout_parked_v1?: unknown;
  readonly thread_id?: string;
  readonly output_limit_reached?: boolean;
  readonly output_limit_sequence?: number | string;
  readonly authorization_requests?: readonly Record<string, unknown>[];
  /**
   * How many of the caller's persistent, cross-conversation memories (#870)
   * this turn's recall injected into the prompt. Stamped by
   * `internal/infra/db/repos.MemoriesRepo.RecordCurrentMemoryUsage`, a
   * best-effort merge (`meta || jsonb_build_object(...)`) into this SAME
   * `chat_message_group.meta` column after the turn is admitted — never
   * present on a turn that recalled nothing (0 is not stamped at all, so
   * "absent" and "0" mean the same thing to a reader).
   */
  readonly memories_used?: number;
  /** ADR-0045: Main started this turn by itself in an unattended run chain (`internal/infra/db/repos/agent_execution_chains.go`). */
  readonly continued_automatically?: boolean;
  /** ADR-0045: the chain position of a continued message. */
  readonly unattended?: { readonly grant_id?: string; readonly chain_root_execution_id?: string; readonly continuation_index?: number };
  /** ADR-0045: the response stopped at its step limit under an unattended grant. */
  readonly step_limit_reached?: boolean;
  /** #4929: the answer was asked for in the run's last permitted step, with the tools withheld. */
  readonly step_limit_answered?: boolean;
  /** ADR-0045 decision 11: the chain's run brief, on the chain root's answer (`{state, brief?}`, contract #1564 §6). Read with `readRunBrief`. */
  readonly run_brief?: unknown;
  /** ADR-0045 decision 11: the goal check of this answer's run (contract #1564 §3, without `continue_text`). Read with `readGoalCheck`. */
  readonly goal_check?: unknown;
}

/**
 * A persisted `message_group` row (lines 36-46, 112-126).
 *
 * `id`/`reply_to_id`/`question_id` are no longer an unevidenced guess: BOTH
 * spellings are wire truth, and ONE payload carries both. The transcript
 * route `GET /elitea_core/messages/prompt_lib/{project}/{conversation}`
 * answers `{"id": "1121", ...}` beside `{"id": "1122", "reply_to_id": 1121}`
 * — measured on the live stack, project 90106 conversation 471 — because Go
 * types the row id `Message.ID string` (`strconv.Itoa` of the DB int) and the
 * FK `ReplyToID *int`
 * (services/elitea-main/internal/api/v2/conversations/handler.go:41,57),
 * while the other producer, `ListMessageGroups`, numbers BOTH
 * (internal/infra/db/repos/conversations.go:1618,1631).
 *
 * No producer emits `question_id` on a persisted row at all — the only writer
 * in this app is `pages/chat/useChatPageData.ts`'s adapter, which synthesises
 * it from a sibling row's `id` and so carries whichever spelling that row
 * had. So the union stays, and every comparison against these three goes
 * through `isMessageRow` in lib/normalise.ts rather than `===`.
 */
export interface MessageGroupWire {
  readonly persisted_trace?: unknown;
  readonly id: string;
  /**
   * The author's chat_participants row id. The Go transcript endpoint
   * (`GET /elitea_core/messages/...`) serialises it as a NUMBER; the
   * message-groups shape carried strings. Absent = the row states no author.
   */
  readonly author_participant_id?: string;
  readonly content: string;
  readonly message_items?: readonly MessageItemWire[];
  readonly created_at: string;
  readonly updated_at?: string;
  readonly reply_to_id?: string;
  readonly question_id?: string;
  readonly task_id?: string;
  readonly is_streaming?: boolean;
  readonly sent_to_id?: string;
  readonly sent_to?: { readonly entity_name?: string };
  readonly likes?: number;
  readonly meta?: MessageGroupMetaWire;
  /** Client contract 1.38 (ADR-0050 decision 7): what the author is. Absent on a row written before it. */
  readonly author_kind?: string;
  /** Client contract 1.38: participant ids the message is addressed to; empty is everyone. */
  readonly addressed_to?: readonly string[];
  /** Client contract 1.38: `all`, or `side` for agent-to-agent talk. */
  readonly visibility?: string;
  /** Client contract 1.38: `human_message`, `agent_mention`, `heartbeat`, `delegation` or `system`. */
  readonly cause?: string;
}
