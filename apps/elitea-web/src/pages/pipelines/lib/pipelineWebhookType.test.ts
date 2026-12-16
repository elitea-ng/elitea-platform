import { describe, expect, it } from 'vitest';

import { selectableWebhookTypes, webhookRotateRequest, webhookTypeHelp, webhookTypeOf } from './pipelineWebhookType';

describe('pipelineWebhookType', () => {
  it('reads the stored provider and auth mode back as a type', () => {
    expect(webhookTypeOf(undefined)).toBe('custom');
    expect(webhookTypeOf({ configured: true, provider: 'gitlab' })).toBe('gitlab');
    expect(webhookTypeOf({ configured: true, auth_mode: 'hmac_sha256', provider: 'github' })).toBe('github');
    expect(webhookTypeOf({ configured: true, auth_mode: 'standard_webhooks_hmac' })).toBe('gitlab_signing');
    expect(webhookTypeOf({ configured: true, auth_mode: 'hmac_sha256', provider: 'custom', signature_header: 'X-Acme' })).toBe('custom_hmac');
  });

  it('sends a body only when the type changes or the trigger is new', () => {
    expect(webhookRotateRequest(undefined, 'custom')).toEqual({ type: 'custom' });
    expect(webhookRotateRequest({ configured: true }, 'custom')).toBeUndefined();
    expect(webhookRotateRequest({ configured: true }, 'github')).toEqual({ type: 'github' });
    expect(webhookRotateRequest({ configured: true }, 'gitlab_signing')).toEqual({ type: 'gitlab', auth_mode: 'standard_webhooks_hmac' });
    expect(webhookRotateRequest({ configured: true, auth_mode: 'hmac_sha256', signature_header: 'X-Acme' }, 'custom_hmac')).toBeUndefined();
  });

  it('offers the signed custom type only when the trigger already is one', () => {
    expect(selectableWebhookTypes('custom').map((option) => option.value)).not.toContain('custom_hmac');
    expect(selectableWebhookTypes('custom_hmac').map((option) => option.value)).toContain('custom_hmac');
  });

  it('describes the carrier of each type, and only Custom mentions a bearer header', () => {
    expect(webhookTypeHelp('custom', undefined)).toContain('X-Webhook-Token');
    expect(webhookTypeHelp('github', undefined)).toContain('X-Hub-Signature-256');
    expect(webhookTypeHelp('github', undefined)).not.toContain('Bearer ');
    expect(webhookTypeHelp('gitlab', undefined)).toContain('X-Gitlab-Token');
  });
});
