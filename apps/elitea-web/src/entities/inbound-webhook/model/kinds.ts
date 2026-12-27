import type { CreateInboundWebhookRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { SingleSelectOption } from '@/shared/ui/SingleSelect';

/**
 * What a person chooses when they make a webhook (ADR-0069): who sends
 * (the provider) and how the call proves itself (the authentication mode).
 * The server refuses the pairs a sender cannot make, so the form offers only
 * the pairs that work: GitHub signs the body, GitLab sends a secret token or
 * a signing token, and a custom sender may use any of the three.
 */
export type WebhookProvider = 'custom' | 'github' | 'gitlab';
export type WebhookAuthMode = 'token' | 'hmac_sha256' | 'standard_webhooks_hmac';
/** What an unattended run does at a step that needs a person. */
export type WebhookApprovalRule = 'fail' | 'skip' | 'notify_and_wait';
/** What a webhook runs: an agent version or a pipeline version. */
export type WebhookTargetKind = 'agent' | 'pipeline';

const WEBHOOK_APPROVAL_RULES: readonly WebhookApprovalRule[] = ['notify_and_wait', 'skip', 'fail'];

/** The authentication modes a provider can use. */
function authModesFor(provider: WebhookProvider): readonly WebhookAuthMode[] {
  switch (provider) {
    case 'github':
      return ['hmac_sha256'];
    case 'gitlab':
      return ['token', 'standard_webhooks_hmac'];
    case 'custom':
      return ['token', 'hmac_sha256', 'standard_webhooks_hmac'];
  }
}

export function providerLabel(provider: string): string {
  switch (provider) {
    case 'github':
      return t('entities.inboundWebhook.provider.github', 'GitHub');
    case 'gitlab':
      return t('entities.inboundWebhook.provider.gitlab', 'GitLab');
    default:
      return t('entities.inboundWebhook.provider.custom', 'Custom sender');
  }
}

export function authModeLabel(mode: string): string {
  switch (mode) {
    case 'hmac_sha256':
      return t('entities.inboundWebhook.auth.hmac', 'Signed body (HMAC-SHA256)');
    case 'standard_webhooks_hmac':
      return t('entities.inboundWebhook.auth.standard', 'Signed body (Standard Webhooks)');
    default:
      return t('entities.inboundWebhook.auth.token', 'Secret token');
  }
}

export function approvalRuleLabel(rule: string): string {
  switch (rule) {
    case 'fail':
      return t('entities.inboundWebhook.approval.fail', 'End the run');
    case 'skip':
      return t('entities.inboundWebhook.approval.skip', 'Skip the step and continue');
    default:
      return t('entities.inboundWebhook.approval.notifyAndWait', 'Notify the owner and wait');
  }
}

export function providerOptions(): SingleSelectOption[] {
  return (['custom', 'github', 'gitlab'] as const).map((value) => ({ label: providerLabel(value), value }));
}

export function authModeOptions(provider: WebhookProvider): SingleSelectOption[] {
  return authModesFor(provider).map((value) => ({ label: authModeLabel(value), value }));
}

export function approvalOptions(): SingleSelectOption[] {
  return WEBHOOK_APPROVAL_RULES.map((value) => ({ label: approvalRuleLabel(value), value }));
}

/** The form of the create dialog. */
export interface WebhookDraft {
  readonly name: string;
  readonly description: string;
  readonly provider: WebhookProvider;
  readonly authMode: WebhookAuthMode;
  /** A custom signed webhook reads its signature from this header. */
  readonly signatureHeader: string;
  /** A GitLab signing token: the platform cannot make one, the person pastes it. */
  readonly signingToken: string;
  /** Event names, comma separated. Empty means every event. */
  readonly events: string;
  readonly allowVariableOverrides: boolean;
  readonly onApproval: WebhookApprovalRule;
}

export const EMPTY_DRAFT: WebhookDraft = {
  name: '',
  description: '',
  provider: 'custom',
  authMode: 'token',
  signatureHeader: '',
  signingToken: '',
  events: '',
  allowVariableOverrides: false,
  onApproval: 'notify_and_wait',
};

/** A draft after the person changed the provider: the mode stays only if the provider can use it. */
export function withProvider(draft: WebhookDraft, provider: WebhookProvider): WebhookDraft {
  const modes = authModesFor(provider);
  return { ...draft, provider, authMode: modes.includes(draft.authMode) ? draft.authMode : (modes[0] ?? 'token') };
}

/** Whether a webhook of this pair needs the person to paste a signing token. */
export function needsSigningToken(provider: string, authMode: string): boolean {
  return provider === 'gitlab' && authMode === 'standard_webhooks_hmac';
}

export type DraftProblem = 'name' | 'header' | 'token';

/** What is still missing before the draft can be sent, or undefined. */
export function draftProblem(draft: WebhookDraft): DraftProblem | undefined {
  if (draft.name.trim() === '') return 'name';
  if (draft.provider === 'custom' && draft.authMode === 'hmac_sha256' && draft.signatureHeader.trim() === '') return 'header';
  if (needsSigningToken(draft.provider, draft.authMode) && draft.signingToken.trim() === '') return 'token';
  return undefined;
}

function parseEvents(text: string): string[] {
  return text
    .split(',')
    .map((event) => event.trim())
    .filter((event) => event !== '');
}

/** The body of the create call. */
export function draftToRequest(draft: WebhookDraft, kind: WebhookTargetKind): CreateInboundWebhookRequest {
  const events = parseEvents(draft.events);
  const description = draft.description.trim();
  return {
    name: draft.name.trim(),
    ...(description === '' ? {} : { description }),
    target_kind: kind,
    type: draft.provider,
    auth_mode: draft.authMode,
    ...(draft.provider === 'custom' && draft.authMode === 'hmac_sha256' ? { signature_header: draft.signatureHeader.trim() } : {}),
    ...(events.length === 0 ? {} : { events }),
    allow_variable_overrides: draft.allowVariableOverrides,
    on_approval_required: draft.onApproval,
    ...(needsSigningToken(draft.provider, draft.authMode) ? { secret: draft.signingToken.trim() } : {}),
  };
}

/**
 * What a webhook of a kind that does not run its version does, in words. A webhook that runs the
 * version needs no line: the version is named beside it. These two are made through the API only.
 */
export function kindNote(kind: string): string | undefined {
  switch (kind) {
    case 'workspace_thread':
      return t('entities.inboundWebhook.kind.thread', 'Continues a chat thread when it is called. It runs no version.');
    case 'external_condition_recheck':
      return t('entities.inboundWebhook.kind.recheck', 'Only asks for an early check of a wait for CI. It starts no run.');
    default:
      return undefined;
  }
}
