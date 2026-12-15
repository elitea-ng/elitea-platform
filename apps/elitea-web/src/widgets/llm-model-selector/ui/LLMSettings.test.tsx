import { screen } from '@testing-library/react';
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

  it('shows Always on with no Off control and coerces off -> auto on fixed_on models', () => {
    const updates: Record<string, unknown> = {};
    const onChangeLLMSettings = (field: string) => (value: unknown) => {
      updates[field] = value;
    };

    renderWithTheme(
      <LLMSettings
        llmSettings={{ max_tokens: 4096, reasoning_effort: 'off' }}
        model={{ name: 'deepseek-r1', supports_reasoning: true, reasoning_control: 'fixed_on' }}
        onChangeLLMSettings={onChangeLLMSettings}
        showStepsLimit={false}
      />,
    );

    expect(screen.getByText('Always on')).toBeInTheDocument();
    expect(screen.queryByRole('slider')).toBeNull();
    expect(updates['reasoning_effort']).toBe('auto');
  });

  it('offers Auto / Off / On (3 stops) on toggle models and 7 stops without Minimal on effort models', () => {
    const { unmount } = renderWithTheme(
      <LLMSettings
        llmSettings={{ max_tokens: 4096, reasoning_effort: 'medium' }}
        model={{ name: 'qwen3', supports_reasoning: true, reasoning_control: 'toggle' }}
        onChangeLLMSettings={() => () => {}}
        showStepsLimit={false}
      />,
    );
    const toggleSlider = screen.getByRole('slider');
    expect(toggleSlider).toHaveAttribute('aria-valuemax', '2');
    expect(toggleSlider).toHaveAttribute('aria-valuetext', 'On');
    expect(screen.getAllByText('On').length).toBeGreaterThanOrEqual(1);
    unmount();

    renderWithTheme(
      <LLMSettings
        llmSettings={{ max_tokens: 4096, reasoning_effort: 'high' }}
        model={{ name: 'gpt-5.4', supports_reasoning: true, reasoning_control: 'effort' }}
        onChangeLLMSettings={() => () => {}}
        showStepsLimit={false}
      />,
    );
    const effortSlider = screen.getByRole('slider');
    expect(effortSlider).toHaveAttribute('aria-valuemax', '6');
    expect(screen.queryByText('Minimal')).toBeNull();
  });
});
