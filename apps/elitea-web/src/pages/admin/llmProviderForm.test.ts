/**
 * The provider dialog's field model: the vLLM Anthropic switch is sent as a
 * JSON boolean (the gateway decodes it into a Go bool), and the keyless
 * Authentication choice hides the stored key and always states the mode.
 */
import { describe, expect, it } from 'vitest';

import {
  endpointOrigin,
  invalidProviderFields,
  missingProviderFields,
  providerAuthMode,
  providerDataFor,
  providerFields,
  supportsWorkloadIdentity,
} from './llmProviderForm';

const keys = (fields: ReturnType<typeof providerFields>) => fields.map((field) => field.key);

describe('vLLM use_anthropic_endpoints', () => {
  it('is a boolean field of vllm only', () => {
    const field = providerFields('vllm').find((item) => item.key === 'use_anthropic_endpoints');
    expect(field?.kind).toBe('boolean');
    expect(keys(providerFields('ollama'))).not.toContain('use_anthropic_endpoints');
  });

  it('is sent as a JSON boolean, false when unticked', () => {
    const base = { api_base: 'http://vllm:8000/v1' };
    expect(providerDataFor('vllm', { ...base, use_anthropic_endpoints: 'true' })['use_anthropic_endpoints']).toBe(true);
    expect(providerDataFor('vllm', base)['use_anthropic_endpoints']).toBe(false);
  });

  it('does not make the form incomplete', () => {
    expect(missingProviderFields('vllm', { api_base: 'http://vllm:8000/v1' }, false)).toEqual([]);
  });
});

describe('keyless provider authentication', () => {
  it('is offered for Bedrock, Azure OpenAI, Vertex AI and DIAL only', () => {
    expect(supportsWorkloadIdentity('amazon_bedrock')).toBe(true);
    expect(supportsWorkloadIdentity('azure_open_ai')).toBe(true);
    expect(supportsWorkloadIdentity('vertex_ai')).toBe(true);
    expect(supportsWorkloadIdentity('ai_dial')).toBe(true);
    expect(supportsWorkloadIdentity('open_ai_azure')).toBe(false);
    expect(supportsWorkloadIdentity('open_ai')).toBe(false);
  });

  it('reads an absent or unknown mode as key', () => {
    expect(providerAuthMode({})).toBe('key');
    expect(providerAuthMode({ auth_mode: 'other' })).toBe('key');
    expect(providerAuthMode({ auth_mode: 'workload_identity' })).toBe('workload_identity');
  });

  it('hides the Vertex service account and sends none in workload identity mode', () => {
    expect(keys(providerFields('vertex_ai', 'workload_identity'))).not.toContain('vertex_credentials');
    const values = {
      auth_mode: 'workload_identity',
      vertex_project: 'proj',
      vertex_location: 'us-central1',
      vertex_credentials: '{"type":"service_account"}',
    };
    const data = providerDataFor('vertex_ai', values);
    expect(data).toEqual({
      vertex_project: 'proj',
      vertex_location: 'us-central1',
      vertex_workload_identity_provider: '',
      vertex_service_account: '',
      auth_mode: 'workload_identity',
    });
    expect(missingProviderFields('vertex_ai', values, false)).toEqual([]);
  });

  it('replaces the DIAL API key with the optional token audience', () => {
    const fields = keys(providerFields('ai_dial', 'workload_identity'));
    expect(fields).not.toContain('api_key');
    expect(fields).toContain('token_audience');
    const data = providerDataFor('ai_dial', {
      auth_mode: 'workload_identity',
      api_base: 'https://dial.example.com',
      api_key: 'stale',
      token_audience: ' https://aud.example.com ',
    });
    expect(data['api_key']).toBeUndefined();
    expect(data['token_audience']).toBe('https://aud.example.com');
    expect(data['auth_mode']).toBe('workload_identity');
    expect(missingProviderFields('ai_dial', { auth_mode: 'workload_identity', api_base: 'https://d' }, false)).toEqual([]);
  });

  it('requires the key again when an edit switches a stored keyless row back to key', () => {
    const values = { auth_mode: 'key', api_base: 'https://dial.example.com' };
    // The stored row holds no key, so a blank key keeps nothing.
    expect(missingProviderFields('ai_dial', values, true, 'workload_identity')).toEqual(['API key']);
    expect(
      missingProviderFields(
        'vertex_ai',
        { auth_mode: 'key', vertex_project: 'p', vertex_location: 'l' },
        true,
        'workload_identity',
      ),
    ).toHaveLength(1);
    // An edit of a stored key row still keeps the blank key.
    expect(missingProviderFields('ai_dial', values, true, 'key')).toEqual([]);
    expect(missingProviderFields('ai_dial', values, true)).toEqual([]);
    // Staying keyless needs no key.
    expect(
      missingProviderFields('ai_dial', { ...values, auth_mode: 'workload_identity' }, true, 'workload_identity'),
    ).toEqual([]);
  });

  it('sends auth_mode key explicitly, so a switch back is stored', () => {
    const data = providerDataFor('ai_dial', { api_base: 'https://dial.example.com', api_key: 'k' });
    expect(data).toMatchObject({ auth_mode: 'key', api_key: 'k' });
    expect(keys(providerFields('ai_dial'))).not.toContain('token_audience');
  });

  it('sends no auth_mode for a type without the choice', () => {
    expect('auth_mode' in providerDataFor('open_ai', { api_key: 'k', auth_mode: 'workload_identity' })).toBe(false);
  });

  it('derives the token audience placeholder from the endpoint origin', () => {
    expect(endpointOrigin('https://dial.example.com/openai/v1')).toBe('https://dial.example.com');
    expect(endpointOrigin('not a url')).toBe('');
  });
});

describe('keyless Bedrock, Azure OpenAI and Vertex federation fields', () => {
  const ARN = 'arn:aws:iam::123456789012:role/elitea';
  const WIF = 'projects/123456789/locations/global/workloadIdentityPools/pool/providers/prov';
  const GUID = '11111111-2222-3333-4444-555555555555';

  it('Bedrock: region required, role optional, no AWS keys in either direction', () => {
    expect(keys(providerFields('amazon_bedrock', 'workload_identity'))).toEqual([
      'aws_region_name',
      'aws_role_arn',
      'aws_role_session_name',
    ]);
    const values = {
      auth_mode: 'workload_identity',
      aws_region_name: 'us-east-1',
      aws_role_arn: ARN,
      aws_access_key_id: 'AKIA',
      aws_secret_access_key: 'secret',
    };
    expect(missingProviderFields('amazon_bedrock', { auth_mode: 'workload_identity' }, false)).toEqual(['AWS region']);
    expect(missingProviderFields('amazon_bedrock', values, false)).toEqual([]);
    expect(providerDataFor('amazon_bedrock', values)).toEqual({
      aws_region_name: 'us-east-1',
      aws_role_arn: ARN,
      aws_role_session_name: '',
      auth_mode: 'workload_identity',
    });
  });

  it('Bedrock: switching back to key drops the role fields and sends the keys', () => {
    const data = providerDataFor('amazon_bedrock', {
      auth_mode: 'key',
      aws_region_name: 'us-east-1',
      aws_role_arn: ARN,
      aws_access_key_id: 'AKIA',
      aws_secret_access_key: 'secret',
    });
    expect(data).toEqual({
      aws_access_key_id: 'AKIA',
      aws_secret_access_key: 'secret',
      aws_region_name: 'us-east-1',
      auth_mode: 'key',
    });
  });

  it('Azure: endpoint required, no API key, tenant and client optional', () => {
    expect(keys(providerFields('azure_open_ai', 'workload_identity'))).toEqual([
      'api_base',
      'api_version',
      'azure_tenant_id',
      'azure_client_id',
    ]);
    const values = {
      auth_mode: 'workload_identity',
      api_base: 'https://r.openai.azure.com',
      azure_tenant_id: GUID,
      api_key: 'leak',
    };
    expect(missingProviderFields('azure_open_ai', { auth_mode: 'workload_identity' }, false)).toEqual([
      'Endpoint (api_base)',
    ]);
    expect(providerDataFor('azure_open_ai', values)).toEqual({
      api_base: 'https://r.openai.azure.com',
      api_version: '',
      azure_tenant_id: GUID,
      azure_client_id: '',
      auth_mode: 'workload_identity',
    });
    expect(Object.keys(providerDataFor('azure_open_ai', { api_base: 'https://r', azure_tenant_id: GUID, api_key: 'k' }))).toEqual([
      'api_key',
      'api_base',
      'api_version',
      'auth_mode',
    ]);
  });

  it('Vertex: optional federation provider and service account', () => {
    const data = providerDataFor('vertex_ai', {
      auth_mode: 'workload_identity',
      vertex_project: 'p',
      vertex_location: 'l',
      vertex_workload_identity_provider: WIF,
      vertex_service_account: 'sa@p.iam.gserviceaccount.com',
    });
    expect(data['vertex_workload_identity_provider']).toBe(WIF);
    expect(data['vertex_service_account']).toBe('sa@p.iam.gserviceaccount.com');
    expect(keys(providerFields('vertex_ai', 'key'))).not.toContain('vertex_workload_identity_provider');
  });

  it('accepts well-formed values and blanks', () => {
    expect(
      invalidProviderFields('amazon_bedrock', {
        auth_mode: 'workload_identity',
        aws_region_name: 'us-gov-west-1',
        aws_role_arn: ARN,
        aws_role_session_name: 'elitea-llm-gateway',
      }),
    ).toEqual({});
    expect(invalidProviderFields('amazon_bedrock', { auth_mode: 'workload_identity' })).toEqual({});
    expect(
      invalidProviderFields('vertex_ai', {
        auth_mode: 'workload_identity',
        vertex_workload_identity_provider: WIF,
        vertex_service_account: 'sa@p.iam.gserviceaccount.com',
      }),
    ).toEqual({});
  });

  it('rejects malformed values by field', () => {
    expect(
      Object.keys(
        invalidProviderFields('amazon_bedrock', {
          auth_mode: 'workload_identity',
          aws_region_name: 'cn-north-1',
          aws_role_arn: 'arn:aws:iam::123:role/x',
          aws_role_session_name: 'x',
        }),
      ),
    ).toEqual(['aws_region_name', 'aws_role_arn', 'aws_role_session_name']);
    expect(
      Object.keys(
        invalidProviderFields('azure_open_ai', {
          auth_mode: 'workload_identity',
          azure_tenant_id: 'nope',
          azure_client_id: GUID,
        }),
      ),
    ).toEqual(['azure_tenant_id']);
    expect(
      Object.keys(
        invalidProviderFields('vertex_ai', {
          auth_mode: 'workload_identity',
          vertex_workload_identity_provider: 'projects/x/locations/global',
          vertex_service_account: 'sa@gmail.com',
        }),
      ),
    ).toEqual(['vertex_workload_identity_provider', 'vertex_service_account']);
    // The server accepts the full resource name and refuses a malformed id;
    // the form agrees with it.
    const vertexInvalid = (provider: string) =>
      Object.keys(
        invalidProviderFields('vertex_ai', {
          auth_mode: 'workload_identity',
          vertex_workload_identity_provider: provider,
        }),
      );
    expect(vertexInvalid(`//iam.googleapis.com/${WIF}`)).toEqual([]);
    expect(
      vertexInvalid('projects/123/locations/global/workloadIdentityPools/Pool_1/providers/prov'),
    ).toEqual(['vertex_workload_identity_provider']);
  });
});
