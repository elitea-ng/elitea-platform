/**
 * lib/normaliseHitlInterrupts.ts — a stored pause, read back on reload.
 *
 * Split out of `./normalise.ts` for the §3.5 file-length budget. A reloaded
 * response must render and GROUP its cards exactly like the live stream did
 * (`features/chat-messages/lib/hitlInterrupts.ts` `normalizeHitlInterrupt`),
 * so this reader keeps the same ancestry fields under the same bounds. The
 * entity layer cannot import the feature, which is why the bounds are restated
 * here; `normalise.test.ts` feeds one recorded pause through both readers and
 * asserts identical hierarchy fields.
 */
import type { AssistantMessage } from '../model/types';
import type { HitlInterruptRawWire, MessageGroupWire, SkillScriptConfirmationDetail } from './wire';
import { idOrNone, type ProjectId } from '@elitea/client-core/ids';

/** Ancestry bounds aligned with Go/Main, Timeline (`1024`), and Worker `MAX_DESCENDANT_THREAD_BYTES` (`events.rs:97`); Worker checkpoint identity (`events.rs:7014`) remains fail-closed at 512 bytes. */
const MAX_AGENT_PATH_TIERS = 6;
const MAX_AGENT_NAME_CHARS = 2048;
const MAX_AGENT_CALL_ID_CHARS = 1024;
/** `elitea.graph.parallel-interrupt.v1` is a reconcile-only summary, never a card. */
const PARALLEL_INTERRUPT_SCHEMA = 'elitea.graph.parallel-interrupt.v1';
const PARALLEL_INTERRUPT_MESSAGE = 'Parallel branches paused.';

type RawRecord = Readonly<Record<string, unknown>>;

interface StoredAgentPathTier {
  readonly name: string;
  readonly call_id: string;
  readonly sibling_ordinal?: number;
}

function text(value: unknown): string {
  return typeof value === 'string' && value.trim() ? value : '';
}

function positiveOrdinal(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : undefined;
}

/**
 * `parent_agent_path` as `[{name, call_id, sibling_ordinal?}]`, or `[]`.
 *
 * Tiers naming nothing are dropped, as live; a path past the Worker's bounds is
 * not one it sends and is dropped whole rather than cut into a different owner.
 */
function agentPathTiers(value: unknown): readonly StoredAgentPathTier[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((tier): tier is RawRecord => Boolean(tier) && typeof tier === 'object')
    .map((tier) => {
      const ordinal = positiveOrdinal(tier['sibling_ordinal']);
      return {
        name: text(tier['name']),
        call_id: text(tier['call_id']),
        ...(ordinal !== undefined ? { sibling_ordinal: ordinal } : {}),
      };
    })
    .filter((tier) => tier.name || tier.call_id);
}

function boundedAgentPath(tiers: readonly StoredAgentPathTier[]): readonly StoredAgentPathTier[] {
  if (tiers.length > MAX_AGENT_PATH_TIERS) return [];
  const bounded = tiers.every(
    (tier) => tier.name.length <= MAX_AGENT_NAME_CHARS && tier.call_id.length <= MAX_AGENT_CALL_ID_CHARS,
  );
  return bounded ? tiers : [];
}

/** Is this stored interrupt the parallel-node aggregate? It is never restored as a card. */
function isParallelAggregate(raw: RawRecord): boolean {
  const data = raw['data'];
  return (
    raw['schema'] === PARALLEL_INTERRUPT_SCHEMA ||
    (Boolean(data) && typeof data === 'object' && (data as RawRecord)['schema'] === PARALLEL_INTERRUPT_SCHEMA) ||
    (raw['message'] === PARALLEL_INTERRUPT_MESSAGE && Array.isArray(raw['cards']))
  );
}

/**
 * The ancestry the live reader keeps: owner from the path's last tier when not
 * stated — read before the bound, exactly as live does.
 */
function hierarchyFields(raw: RawRecord): Record<string, unknown> {
  const tiers = agentPathTiers(raw['parent_agent_path']);
  const path = boundedAgentPath(tiers);
  const owner = tiers[tiers.length - 1];
  const ordinal = positiveOrdinal(raw['sibling_ordinal']);
  return {
    parent_agent_name: text(raw['parent_agent_name']) || owner?.name || '',
    parent_agent_call_id: text(raw['parent_agent_call_id']) || owner?.call_id || '',
    parent_agent_path: path,
    ...(ordinal !== undefined ? { sibling_ordinal: ordinal } : {}),
  };
}

/**
 * The clarifying questions of a stored `ask_user` pause, or `[]`. Anything
 * that is not an array is dropped — the card iterates this.
 */
function hitlQuestionsField(raw: RawRecord): readonly unknown[] {
  const questions = raw['questions'];
  return Array.isArray(questions) ? questions : [];
}

/** The stored actions when they are a list of strings; otherwise the answerable default, as live. */
function storedHitlActions(value: unknown): readonly string[] {
  return Array.isArray(value) && value.every((action) => typeof action === 'string')
    ? value
    : ['approve', 'reject'];
}

/** chat.helpers.js:88-105 `buildHitlInterruptFromRaw`, the display half. Typed as the live `pickString` reads them. */
function hitlDisplayFields(wire: HitlInterruptRawWire): Record<string, unknown> {
  const message: unknown = wire.message;
  return {
    message: typeof message === 'string' && message ? message : 'Please review and take action.',
    node_name: wire.node_name || '',
    available_actions: storedHitlActions(wire.available_actions),
    routes: wire.routes || {},
    edit_state_key: wire.edit_state_key || '',
    guardrail_type: wire.guardrail_type || '',
    tool_name: wire.tool_name || '',
    toolkit_name: wire.toolkit_name || '',
  };
}

function normalizeArtifactLabel(item: unknown): string {
  if (typeof item === 'string') return item.trim().slice(0, 512);
  if (item && typeof item === 'object' && !Array.isArray(item)) {
    const rec = item as RawRecord;
    return text(rec['path']).slice(0, 512) || text(rec['artifact_id']).slice(0, 512);
  }
  return '';
}

function projectIdOrNone(value: unknown): ProjectId | undefined {
  return idOrNone(value);
}

function normalizeArtifacts(value: unknown): readonly string[] {
  return Array.isArray(value) ? value.slice(0, 16).map(normalizeArtifactLabel).filter(Boolean) : [];
}

function buildSkillConfirmation(
  skillName: string,
  publisherId: ProjectId | undefined,
  scriptPath: string,
  scriptSha: string,
  artifacts: readonly string[],
): SkillScriptConfirmationDetail {
  return {
    ...(skillName ? { skill_name: skillName } : {}),
    ...(publisherId !== undefined ? { publisher_project_id: publisherId } : {}),
    ...(scriptPath ? { script_path: scriptPath } : {}),
    ...(scriptSha ? { script_sha256: scriptSha } : {}),
    input_artifacts: artifacts,
  };
}

function normalizeSkillConfirmation(value: unknown): SkillScriptConfirmationDetail | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  const rec = value as RawRecord;
  const skillName = text(rec['skill_name']).slice(0, 256);
  const publisherId = projectIdOrNone(rec['publisher_project_id']);
  const scriptPath = text(rec['script_path']).slice(0, 512);
  const scriptSha = text(rec['script_sha256']).slice(0, 64);
  const artifacts = normalizeArtifacts(rec['input_artifacts']);
  const empty = !skillName && publisherId === undefined && !scriptPath && !scriptSha && artifacts.length === 0;
  return empty ? undefined : buildSkillConfirmation(skillName, publisherId, scriptPath, scriptSha, artifacts);
}

/** chat.helpers.js:88-105 `buildHitlInterruptFromRaw`, ported, plus the hierarchy the live path keeps. */
function buildHitlInterruptFromRaw(wire: HitlInterruptRawWire): Record<string, unknown> {
  const raw = wire as RawRecord;
  const childThreadId = wire.child_thread_id || '';
  const skillConfirmation = normalizeSkillConfirmation(raw['skill_script_confirmation']);
  return {
    ...hitlDisplayFields(wire),
    // A pause reloaded from the store must render the same controls the live
    // stream rendered. Without this the answer card came back after a refetch
    // with its question and no way to answer it.
    questions: hitlQuestionsField(raw),
    interrupt_id: text(raw['interrupt_id']),
    toolkit_type: wire.toolkit_type || '',
    action_label: wire.action_label || '',
    tool_args: wire.tool_args ?? null,
    policy_message: wire.policy_message || '',
    resolved_target: wire.resolved_target || '',
    tool_call_id: wire.tool_call_id || '',
    child_thread_id: childThreadId,
    thread_id: wire.thread_id || '',
    resume_strategy: text(raw['resume_strategy']) || (childThreadId ? 'aggregate_child' : 'single'),
    ...(skillConfirmation ? { skill_script_confirmation: skillConfirmation } : {}),
    ...hierarchyFields(raw),
  };
}

/** A stored `fanout_parked_v1` (contract §8): an object with a `pending` list. */
function isParkedMeta(value: unknown): boolean {
  return Boolean(value) && typeof value === 'object' && Array.isArray((value as RawRecord)['pending']);
}

/** HITL resume-state reconstruction (convertChatConversationMessages.js:271-285) — #4823. */
export function assistantHitlFields(
  meta: MessageGroupWire['meta'],
): Partial<Pick<AssistantMessage, 'hitlInterrupt' | 'hitlInterrupts' | 'threadId'>> {
  const rawInterrupts = (Array.isArray(meta?.hitl_interrupts) ? meta.hitl_interrupts : []).filter(
    (raw) => !isParallelAggregate(raw as RawRecord),
  );
  const hitlInterrupts = rawInterrupts.length > 0 ? rawInterrupts.map(buildHitlInterruptFromRaw) : undefined;
  const single = meta?.hitl_interrupt;
  const hitlInterrupt =
    single && !isParallelAggregate(single as RawRecord) ? buildHitlInterruptFromRaw(single) : hitlInterrupts?.[0];
  return {
    ...(hitlInterrupt !== undefined ? { hitlInterrupt } : {}),
    ...(hitlInterrupts !== undefined ? { hitlInterrupts } : {}),
    ...(meta?.thread_id !== undefined ? { threadId: meta.thread_id } : {}),
  };
}

/**
 * A response Main parked on per-interrupt cards (fan-out contract v1.1 §8):
 * its cards live in the interrupt ledger, not in this row, and the flag is
 * what makes the chat read them back (`useInterruptLedger`).
 */
export function assistantParkedFields(meta: MessageGroupWire['meta']): Partial<Pick<AssistantMessage, 'fanoutParked'>> {
  return isParkedMeta(meta?.fanout_parked_v1) ? { fanoutParked: true } : {};
}
