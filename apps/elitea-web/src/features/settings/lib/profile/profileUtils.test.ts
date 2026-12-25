import { describe, expect, it } from 'vitest';

import {
  createContextStrategyFormData,
  deserializeProfileFormData,
  parseModelValue,
  PROFILE_INITIAL_VALUES,
  ProfileValidationSchema,
  serializeProfileFormData,
} from './profileUtils';

describe('serializeProfileFormData', () => {
  const defaultModel = { name: 'gpt-4', project_id: '00000010-0000-4000-8001-000000000000' };

  it('returns defaults with model info when authorData is undefined', () => {
    const result = serializeProfileFormData(undefined, defaultModel);
    expect(result.persona).toBe('');
    const llm = result.summary_llm_settings as Record<string, unknown>;
    expect(llm.model_name).toBe('gpt-4');
    expect(llm.model_project_id).toBe('00000010-0000-4000-8001-000000000000');
  });

  it('serializes personalization persona and instructions', () => {
    const result = serializeProfileFormData({ personalization: { persona: 'friendly', default_instructions: 'Be kind' } }, null);
    expect(result.persona).toBe('friendly');
    expect(result.default_instructions).toBe('Be kind');
  });

  it('defaults persona to generic when empty', () => {
    const result = serializeProfileFormData({ personalization: {} }, null);
    expect(result.persona).toBe('generic');
  });

  it('serializes context management fields', () => {
    const result = serializeProfileFormData({
      personalization: { default_context_management: { enabled: true, budget_mode: 'full', preserve_recent_messages: 5 } },
    }, null);
    expect(result.context_enabled).toBe(true);
    expect(result.budget_mode).toBe('full');
    expect(result.preserve_recent_messages).toBe(5);
  });

  it('serializes summarization fields', () => {
    const result = serializeProfileFormData({
      personalization: { default_summarization: { enable_summarization: true, summary_instructions: 'summarize', summary_model_name: 'claude', summary_model_project_id: '00000042-0000-4000-8001-000000000000', target_summary_tokens: 2048 } },
    }, null);
    expect(result.enable_summarization).toBe(true);
    const llm = result.summary_llm_settings as Record<string, unknown>;
    expect(llm.instructions).toBe('summarize');
    expect(llm.model_name).toBe('claude');
    expect(llm.model_project_id).toBe('00000042-0000-4000-8001-000000000000');
    expect(llm.max_tokens).toBe(2048);
  });

  it('falls back to defaultModel for summarization model_name', () => {
    const result = serializeProfileFormData({ personalization: { default_summarization: {} } }, defaultModel);
    const llm = result.summary_llm_settings as Record<string, unknown>;
    expect(llm.model_name).toBe('gpt-4');
    expect(llm.model_project_id).toBe('00000010-0000-4000-8001-000000000000');
  });
});

describe('deserializeProfileFormData', () => {
  it('nests form values under personalization', () => {
    const result = deserializeProfileFormData({
      persona: 'friendly',
      default_instructions: 'hi',
      context_enabled: true,
      budget_mode: 'full',
      preserve_recent_messages: 3,
      enable_summarization: false,
      summary_llm_settings: { instructions: 's', model_name: 'm', model_project_id: 'p', max_tokens: 1024 },
    });
    const p = result.personalization as Record<string, unknown>;
    expect(p.persona).toBe('friendly');
    expect(p.default_instructions).toBe('hi');
    const cm = p.default_context_management as Record<string, unknown>;
    expect(cm.enabled).toBe(true);
    expect(cm.budget_mode).toBe('full');
    const s = p.default_summarization as Record<string, unknown>;
    expect(s.enable_summarization).toBe(false);
    expect(s.summary_model_name).toBe('m');
    expect(s.target_summary_tokens).toBe(1024);
  });
});

describe('createContextStrategyFormData', () => {
  it('reshapes formik values into context strategy form data', () => {
    const result = createContextStrategyFormData({
      ...PROFILE_INITIAL_VALUES,
      context_enabled: true,
      budget_mode: 'balanced',
      preserve_recent_messages: 2,
      enable_summarization: true,
    });
    expect(result.enabled).toBe(true);
    expect(result.budget_mode).toBe('balanced');
    expect(result.preserve_recent_messages).toBe(2);
    expect(result.enable_summarization).toBe(true);
  });
});

describe('parseModelValue', () => {
  it('parses model name and project id from separator-delimited string', () => {
    const result = parseModelValue('gpt-4$$$00000042-0000-4000-8001-000000000000');
    expect(result.modelName).toBe('gpt-4');
    expect(result.modelProjectId).toBe('00000042-0000-4000-8001-000000000000');
  });

  it('keeps a GUID project id as it is, in lower case', () => {
    const result = parseModelValue('gpt-4$$$0F8FAD5B-D9CB-469F-A165-70867728950E');
    expect(result.modelProjectId).toBe('0f8fad5b-d9cb-469f-a165-70867728950e');
  });

  it('returns null for a project id that is not a GUID, an old number included', () => {
    expect(parseModelValue('gpt-4$$$abc').modelProjectId).toBeNull();
    expect(parseModelValue('gpt-4$$$42').modelProjectId).toBeNull();
  });

  it('returns null project id when no separator', () => {
    const result = parseModelValue('claude-3');
    expect(result.modelName).toBe('claude-3');
    expect(result.modelProjectId).toBeNull();
  });

  it('handles empty string', () => {
    expect(parseModelValue('')).toEqual({ modelName: '', modelProjectId: null });
  });
});

describe('ProfileValidationSchema', () => {
  it('accepts the GUID of the summary model project, so an autosave of the profile is sent', () => {
    const values = {
      ...PROFILE_INITIAL_VALUES,
      summary_llm_settings: { ...PROFILE_INITIAL_VALUES.summary_llm_settings, model_project_id: '00000010-0000-4000-8001-000000000000' },
    };
    expect(ProfileValidationSchema.isValidSync(values)).toBe(true);
  });
});
