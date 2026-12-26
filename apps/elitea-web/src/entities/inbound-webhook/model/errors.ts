import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { InboundWebhookConnectionsRefusal } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { grantCodeText, grantRefusalText } from './grantText';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

interface WebhookFailure {
  readonly status: number;
  readonly code: string | undefined;
  readonly message: string | undefined;
  readonly body: unknown;
}

/** The status, the code and the message of an answer the server refused, or undefined for anything else. */
function webhookFailureOf(error: unknown): WebhookFailure | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  const body = error.failure.body;
  const code = isRecord(body) && typeof body['code'] === 'string' ? body['code'] : undefined;
  const message = isRecord(body) && typeof body['error'] === 'string' ? body['error'] : undefined;
  return { status: error.failure.status, code, message, body };
}

/** The connections the server refused for a webhook that runs with nobody to sign in, or undefined. */
export function connectionsRefusalOf(error: unknown): InboundWebhookConnectionsRefusal | undefined {
  const failure = webhookFailureOf(error);
  if (failure?.status !== 422 || failure.code !== 'webhook_connections_refused') return undefined;
  const body = failure.body as InboundWebhookConnectionsRefusal;
  return Array.isArray(body.connections) ? body : undefined;
}

function codedText(code: string): string | undefined {
  switch (code) {
    case 'webhook_name_taken':
      return t('entities.inboundWebhook.error.nameTaken', 'Another webhook of this version has this name. Choose another name.');
    case 'webhook_run_permission_required':
      return t(
        'entities.inboundWebhook.error.runPermission',
        'A webhook runs with the access of its owner, and you may not run this version. Ask a project administrator for the permission to run it.',
      );
    case 'webhook_not_owner':
      return t('entities.inboundWebhook.error.notOwner', 'Only the owner of a webhook can change it. The owner is the member who made it.');
    case 'webhook_revoked':
      return t('entities.inboundWebhook.error.revoked', 'This webhook is revoked and cannot be changed. Make a new one.');
    case 'webhook_state_conflict':
      return t('entities.inboundWebhook.error.stateConflict', 'The webhook is in a state that does not allow this. The list was refreshed; check its state and try again.');
    case 'webhook_rotation_in_progress':
      return t(
        'entities.inboundWebhook.error.rotationRunning',
        'A rotation is already running. Wait until the old secret ends, or choose Regenerate to end it now.',
      );
    case 'webhook_secret_required':
      return t('entities.inboundWebhook.error.secretRequired', 'Paste the signing token from GitLab. The platform cannot make one.');
    case 'webhook_version_other_application':
      return t('entities.inboundWebhook.error.otherApplication', 'Choose a version of the same agent or pipeline.');
    case 'webhook_kind_differs':
      return t('entities.inboundWebhook.error.kindDiffers', 'That version is of another kind, so the webhook cannot run it.');
    default:
      return undefined;
  }
}

function stringField(body: Record<string, unknown>, key: string): string | undefined {
  const value = body[key];
  return typeof value === 'string' ? value : undefined;
}

/** The words for a refused grant: the reason, the tool it is about, and what changed when a choice no longer holds. */
function refusedGrantText(raw: unknown): string {
  const body = isRecord(raw) ? raw : {};
  return grantRefusalText(stringField(body, 'reason'), stringField(body, 'tool'), stringField(body, 'lapse_reason'));
}

/** The sentence for a refused webhook call, in the person's language. */
export function webhookErrorText(error: unknown): string {
  const failure = webhookFailureOf(error);
  if (failure === undefined) return t('entities.inboundWebhook.error.generic', 'That change could not be saved. Try again.');
  if (failure.code === 'webhook_grant_refused') return refusedGrantText(failure.body);
  const coded = failure.code === undefined ? undefined : (grantCodeText(failure.code) ?? codedText(failure.code));
  if (coded !== undefined) return coded;
  if (failure.status === 403) {
    return t('entities.inboundWebhook.error.forbidden', 'You do not have the permission to do this in this project.');
  }
  if (failure.status === 404) {
    return t('entities.inboundWebhook.error.notFound', 'This webhook or version no longer exists in this project. The list was refreshed.');
  }
  return failure.message ?? t('entities.inboundWebhook.error.generic', 'That change could not be saved. Try again.');
}

export function connectionReasonText(reason: string): string {
  switch (reason) {
    case 'sign_in_needed':
      return t('entities.inboundWebhook.connection.signInNeeded', 'A person must sign in to use it');
    case 'rejected':
      return t('entities.inboundWebhook.connection.rejected', 'It was rejected for the owner');
    default:
      return t('entities.inboundWebhook.connection.notResolved', 'It could not be found for the owner');
  }
}

/**
 * Whether a write may have gone through although no answer came: the connection broke or ran out,
 * or a gateway answered for a server that may have committed. A refusal the server wrote is never this.
 */
export function answerMayBeLost(error: unknown): boolean {
  if (!(error instanceof EliteaApiError)) return false;
  const failure = error.failure;
  return failure.kind === 'network' || failure.kind === 'aborted' || (failure.kind === 'http' && failure.status >= 500);
}
