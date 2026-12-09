import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { LLMSettings } from './LLMSettings';

describe('LLMSettings default initialization', () => {
  it('does not inject temperature default for reasoning-capable models', () => {
    const updates: Record<string, unknown> = {};
    const onChangeLLMSettings = (field: string) => (value: unknown) => {
      updates[field] = value;
    };

    renderWithTheme(
      <LLMSettings
        llmSettings={{ max_tokens: 4096 }}
        model={{ name: 'global.openai.gpt-6-luna', supports_reasoning: true }}
        onChangeLLMSettings={onChangeLLMSettings}
        showStepsLimit={false}
      />,
    );

    expect(updates).not.toHaveProperty('temperature');
    expect(updates).toHaveProperty('reasoning_effort');
  });

  it('injects temperature default for non-reasoning models when missing', () => {
    const updates: Record<string, unknown> = {};
    const onChangeLLMSettings = (field: string) => (value: unknown) => {
      updates[field] = value;
    };

    renderWithTheme(
      <LLMSettings
        llmSettings={{ max_tokens: 4096 }}
        model={{ name: 'gpt-4o', supports_reasoning: false }}
        onChangeLLMSettings={onChangeLLMSettings}
        showStepsLimit={false}
      />,
    );

    expect(updates).toHaveProperty('temperature', 0.6);
  });
});
