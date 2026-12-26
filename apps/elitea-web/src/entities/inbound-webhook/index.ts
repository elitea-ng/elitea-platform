/**
 * Public API — spec §3.3: named exports only.
 *
 * The inbound webhooks of an agent or pipeline version (ADR-0069): the one
 * `Webhooks` section both editors show, and the read the other screens use to
 * say whether a version starts from a webhook.
 */
export { Webhooks } from './ui/Webhooks';
export { toWebhookScope, useVersionWebhooks } from './api/useVersionWebhooks';
export { GrantToolList } from './ui/GrantToolList';
export { LegacyTriggerList } from './ui/LegacyTriggerList';
export { WebhookTable } from './ui/WebhookTable';
