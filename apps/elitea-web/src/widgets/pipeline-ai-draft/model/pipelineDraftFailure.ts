/**
 * What went wrong with a click, as a state the dialog can word. Every refusal
 * the contract names has its own kind; nothing is folded into "failed".
 */
import type { DraftFailureIssue, DraftStreamFailure } from '@elitea/client-core/agent-builder';

export type DraftFailureKind =
  /** 409: the saved version moved since the editor loaded it. */
  | 'moved'
  /** 409: the version is published and read-only. */
  | 'published'
  /** 422: the answer was not valid after the one repair; the issues name the rules. */
  | 'invalid'
  /** 422: the answer was cut off before it was complete. */
  | 'cutOff'
  /** 422: the answer was not a pipeline at all. */
  | 'unparseable'
  /** 422: the request or the answer held a credential. */
  | 'credentials'
  /** 422: a large pipeline and no node selected, or an operation on a node the model was not shown. */
  | 'outOfScope'
  /** 422: the selected nodes are too much text to send, or more than 128 were selected: select fewer. */
  | 'selectFewer'
  /** 422: the saved pipeline is not valid, so no model was called. */
  | 'baseUnreadable'
  /** 422: the saved text has a form the draft cannot change safely (anchors, merge keys, several documents, flow-style nodes). */
  | 'unpatchable'
  /** 500: the server could not load the pipeline rules. */
  | 'schemaUnavailable'
  /** 422: more than 16 nodes would change. */
  | 'tooMany'
  /** 422: a field of the request is missing. */
  | 'request'
  /** 402: the project's budget is used up. */
  | 'budget'
  /** 501 or 503: no model backend or no draft route here. */
  | 'unavailable'
  /** 502: the gateway did not complete the request. */
  | 'gateway'
  /** 404 or 403: the pipeline or version is not there, or not the caller's to change. */
  | 'notFound'
  | 'forbidden'
  /** The connection closed before the draft was complete. */
  | 'streamCut'
  /** The request did not reach the server. */
  | 'network'
  | 'other';

const BY_CODE: Readonly<Record<string, DraftFailureKind>> = {
  pipeline_draft_base_moved: 'moved',
  pipeline_version_published: 'published',
  pipeline_draft_invalid: 'invalid',
  pipeline_draft_cut_off: 'cutOff',
  pipeline_draft_unparseable: 'unparseable',
  pipeline_draft_credentials: 'credentials',
  pipeline_draft_out_of_scope: 'outOfScope',
  pipeline_draft_too_many_changes: 'tooMany',
  pipeline_draft_request_invalid: 'request',
  pipeline_draft_budget: 'budget',
  pipeline_draft_not_available: 'unavailable',
  pipeline_schema_unavailable: 'schemaUnavailable',
  pipeline_draft_unpatchable: 'unpatchable',
  gateway_failed: 'gateway',
  stream_cut: 'streamCut',
  network: 'network',
};

const BY_STATUS: Readonly<Record<number, DraftFailureKind>> = {
  402: 'budget',
  403: 'forbidden',
  404: 'notFound',
  501: 'unavailable',
  502: 'gateway',
  503: 'unavailable',
};

/** Issue codes that say more than the refusal's own code does. */
function kindOfIssues(base: DraftFailureKind | undefined, issues: readonly DraftFailureIssue[]): DraftFailureKind | undefined {
  if (base === 'invalid' && issues.some((issue) => issue.code === 'R_BASE_UNREADABLE')) return 'baseUnreadable';
  if (base === 'outOfScope' && issues.some((issue) => issue.code === 'R_SELECT_FEWER')) return 'selectFewer';
  if (base === 'request' && issues.some((issue) => issue.field === 'selected_node_ids')) return 'selectFewer';
  return undefined;
}

export function failureKind(failure: DraftStreamFailure): DraftFailureKind {
  const base = BY_CODE[failure.code];
  return kindOfIssues(base, failure.issues ?? []) ?? base ?? BY_STATUS[failure.status] ?? 'other';
}

/** The rules a refusal broke, in the server's order; empty when it named none. */
export function failureIssues(failure: DraftStreamFailure): readonly DraftFailureIssue[] {
  return failure.issues ?? [];
}
