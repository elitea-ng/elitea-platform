import type { PipelineInboundTrigger, PipelineInboundTriggerModeRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { SingleSelectOption } from '@/shared/ui/SingleSelect';

/**
 * The webhook type a pipeline's "Triggers & schedules" card offers (issue
 * 3782). It is the stored `provider` and `auth_mode` the create/rotate route
 * already takes, read back the same way the webhook dialog and the agent
 * panel read them. `custom_hmac` is a signed trigger minted through the API
 * with a header of its own: it is shown, never offered, and a rotate keeps it.
 */
export type PipelineWebhookType = 'custom' | 'github' | 'gitlab' | 'gitlab_signing' | 'custom_hmac';

const GITHUB_SIGNATURE_HEADER = 'x-hub-signature-256';

const TYPE_LABELS: readonly SingleSelectOption[] = [
  { label: 'Custom (bearer secret)', value: 'custom' },
  { label: 'GitHub (signed payload)', value: 'github' },
  { label: 'GitLab (secret token)', value: 'gitlab' },
  { label: 'GitLab (signing token)', value: 'gitlab_signing' },
  { label: 'Custom (signed payload)', value: 'custom_hmac' },
];

/** The types a person may pick: `custom_hmac` only when the stored trigger already is one. */
export function selectableWebhookTypes(stored: PipelineWebhookType): SingleSelectOption[] {
  return TYPE_LABELS.filter((option) => option.value !== 'custom_hmac' || stored === 'custom_hmac').map((option) => ({ ...option }));
}

/** The stored row as a type. A row with no mode is Custom. */
export function webhookTypeOf(trigger: PipelineInboundTrigger | undefined): PipelineWebhookType {
  if (trigger?.auth_mode === 'hmac_sha256') {
    const header = (trigger.signature_header ?? '').toLowerCase();
    return trigger.provider === 'github' || header === GITHUB_SIGNATURE_HEADER ? 'github' : 'custom_hmac';
  }
  if (trigger?.auth_mode === 'standard_webhooks_hmac') return 'gitlab_signing';
  return trigger?.provider === 'gitlab' ? 'gitlab' : 'custom';
}

/** A select value back to a type; anything unknown is Custom. */
export function webhookTypeFromValue(value: string): PipelineWebhookType {
  return TYPE_LABELS.some((option) => option.value === value) ? (value as PipelineWebhookType) : 'custom';
}

/**
 * The body a create/rotate sends: none when a live trigger keeps its type
 * (the server then keeps every stored setting, header included), and the
 * type's own body otherwise.
 */
export function webhookRotateRequest(trigger: PipelineInboundTrigger | undefined, type: PipelineWebhookType): PipelineInboundTriggerModeRequest | undefined {
  if (type === 'custom_hmac') return undefined;
  if (trigger?.configured === true && webhookTypeOf(trigger) === type) return undefined;
  if (type === 'gitlab_signing') return { type: 'gitlab', auth_mode: 'standard_webhooks_hmac' };
  return { type };
}

/** What the sender must be configured with, per type — the help line under the select. */
export function webhookTypeHelp(type: PipelineWebhookType, signatureHeader: string | undefined): string {
  switch (type) {
    case 'github':
      return t(
        'pages.pipelines.editPipeline.triggers.trigger.helpGithub',
        'GitHub signs the request body with the secret and sends the digest in {{header}}. Set the secret in the repository’s webhook settings; no Authorization header is sent or accepted.',
        { header: signatureHeader ?? 'X-Hub-Signature-256' },
      );
    case 'gitlab':
      return t(
        'pages.pipelines.editPipeline.triggers.trigger.helpGitlab',
        'GitLab sends the secret token as-is in X-Gitlab-Token. Paste the secret into the webhook’s Secret token field in GitLab.',
      );
    case 'gitlab_signing':
      return t(
        'pages.pipelines.editPipeline.triggers.trigger.helpGitlabSigning',
        'GitLab signs webhook-id, webhook-timestamp and the body with the signing token and sends it in webhook-signature. Deliveries older than five minutes are refused.',
      );
    case 'custom_hmac':
      return t(
        'pages.pipelines.editPipeline.triggers.trigger.helpCustomHmac',
        'The sender signs the body with the secret and sends the hex digest in {{header}}. Rotating keeps this header.',
        { header: signatureHeader ?? '' },
      );
    case 'custom':
      return t(
        'pages.pipelines.editPipeline.triggers.trigger.helpCustom',
        'Send the secret as an Authorization: Bearer, X-Elitea-Trigger-Token or X-Webhook-Token header where you can. A URL is written to proxy logs.',
      );
  }
}
