/**
 * "Run to completion" in the cloud chat (ADR-0045 decisions 1 and 2). It is
 * on by default: each message the person sends carries a grant (`unattended`
 * on the send body) with a new grant id, so each send starts a new run chain
 * that continues at the step limit and at the output limit, up to the chain
 * limits. The sensitive tools stay off until the person selects them.
 *
 * The choice is kept per conversation, across reloads too (issue 4089), except
 * the sensitive tools it names: they answer for the person, an opt-in for the
 * task at hand, so a reload clears them and the person selects them again.
 * A new conversation
 * starts on, with the default grant. A new chat that gets its first
 * conversation (no key, then a key) keeps its choice: that send created it.
 * The sensitive tools that the grant names must be tools of the
 * conversation's agent; a tool that is not (the agent changed) is dropped
 * from the send. When an administrator turned grants off, the control hides
 * and no grant goes out (`useGrantsTurnedOff`).
 */
import { useCallback } from 'react';

import {
  defaultChoice,
  grantToSend,
  grantsTurnedOff,
  readChoice,
  toCloudGrant,
  useGrantsTurnedOff,
  type RunChoice,
  type SensitiveToolRef,
} from '@/features/unattended';

import { createConversationChoiceStore } from './conversationChoiceStore';
import { useConversationChoice, type ConversationKey } from './useConversationChoice';
import { useStableRef } from './useStableRef';

export interface ChatBoxUnattended {
  /** False where the control does not show (the agent editor's Test panel, or grants are off): no grant goes out. */
  readonly shown: boolean;
  readonly choice: RunChoice;
  readonly setChoice: (next: RunChoice) => void;
  /** The agent tools the grant can name; undefined when the conversation has no agent. */
  readonly sensitiveTools: readonly SensitiveToolRef[] | undefined;
  /** The `unattended` field of the next send, or undefined while the control is off or hidden. */
  readonly wire: () => Record<string, unknown> | undefined;
}

const kept = createConversationChoiceStore<RunChoice>({
  storageKey: 'chat.runToCompletion',
  parse: readChoice,
  toStored: (choice) => ({ ...choice, grant: { ...choice.grant, sensitive_tools: [] } }),
});

const sameTool = (a: SensitiveToolRef, b: SensitiveToolRef): boolean => a.toolkit === b.toolkit && a.tool === b.tool;

/**
 * The grant as it goes on the next send: only the named tools that the agent
 * still has. It names no grant id: Main derives it from the conversation and
 * the message's question id, so a retried send is the same grant and a new
 * send is a new one.
 */
export function grantForSend(choice: RunChoice, tools: readonly SensitiveToolRef[] | undefined, grantId?: string): Record<string, unknown> | undefined {
  const grant = grantToSend(choice, 'cloud');
  if (grant === null) return undefined;
  const named = grant.sensitive_tools.filter((tool) => tools?.some((option) => sameTool(option, tool)) === true);
  const result = toCloudGrant({ ...grant, sensitive_tools: named }, grantId);
  return result.ok ? { ...result.grant } : undefined;
}

const PIPELINE_KINDS = new Set(['pipeline', 'state_graph']);

interface AgentTypeShape {
  readonly entity_name?: unknown;
  readonly entityName?: unknown;
  readonly agent_type?: unknown;
  readonly agentType?: unknown;
  readonly type?: unknown;
  readonly kind?: unknown;
  readonly entity_settings?: { readonly agent_type?: unknown; readonly agentType?: unknown } | null;
  readonly entitySettings?: { readonly agent_type?: unknown; readonly agentType?: unknown } | null;
}

function asAgentTypeShape(record: unknown): AgentTypeShape | undefined {
  return typeof record === 'object' && record !== null ? record : undefined;
}

function isPipelineKind(value: unknown): boolean {
  return typeof value === 'string' && PIPELINE_KINDS.has(value.trim());
}

function readExplicitAgentType(record: unknown): string | undefined {
  const row = asAgentTypeShape(record);
  if (!row) return undefined;
  const candidates = [
    row.agent_type,
    row.agentType,
    row.entity_settings?.agent_type,
    row.entity_settings?.agentType,
    row.entitySettings?.agent_type,
    row.entitySettings?.agentType,
  ];
  for (const candidate of candidates) {
    if (typeof candidate === 'string' && candidate.trim() !== '') return candidate.trim();
  }
  return undefined;
}

function readPipelineType(record: unknown): boolean {
  const row = asAgentTypeShape(record);
  if (!row) return false;
  return [
    row.entity_name,
    row.entityName,
    row.type,
    row.kind,
    readExplicitAgentType(row),
  ].some(isPipelineKind);
}

/** Whether `participant` represents an application entity (which may be either a classic agent or a pipeline). */
export function isApplicationParticipant(participant: unknown): boolean {
  const row = asAgentTypeShape(participant);
  return row?.entity_name === 'application' || row?.entityName === 'application';
}

/** Whether `record` carries an explicit non-empty `agent_type` (on the object or in `entity_settings`). */
export function hasExplicitAgentType(record: unknown): boolean {
  return readExplicitAgentType(record) !== undefined;
}

/** Whether the target participant (or its resolved version details) is a pipeline (`pipeline` / `state_graph`). */
export function isPipelineParticipant(participant: unknown, versionDetails?: unknown): boolean {
  return readPipelineType(participant) || readPipelineType(versionDetails);
}

export function useChatBoxUnattended(conversation: ConversationKey, sensitiveTools: readonly SensitiveToolRef[] | undefined, offered = true): ChatBoxUnattended {
  const grantsOff = useGrantsTurnedOff();
  const [choice, setChoice] = useConversationChoice(kept, conversation, defaultChoice);
  const shown = offered && !grantsOff;
  const latest = useStableRef({ choice, shown, sensitiveTools });
  const wire = useCallback(() => {
    const current = latest.current;
    return current.shown && !grantsTurnedOff() ? grantForSend(current.choice, current.sensitiveTools) : undefined;
  }, [latest]);
  return { shown, choice, setChoice, sensitiveTools, wire };
}
