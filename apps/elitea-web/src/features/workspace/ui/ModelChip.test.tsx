import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ModelChip, modelChipLabel, type ModelOption } from './ModelChip';

const MODELS: ModelOption[] = [
  { name: 'gpt-5', description: 'Reasons', supportsReasoning: true },
  { name: 'deepseek-r1', supportsReasoning: true, reasoningControl: 'fixed_on' },
  { name: 'qwen3', supportsReasoning: true, reasoningControl: 'toggle' },
  { name: 'gpt-4o-mini', supportsReasoning: false },
];

describe('ModelChip', () => {
  it('names the current model and its effort, or the agent’s before it is known', () => {
    expect(modelChipLabel('gpt-5', 'high')).toBe('gpt-5 · High');
    expect(modelChipLabel('gpt-5', 'xhigh')).toBe('gpt-5 · Extra high');
    expect(modelChipLabel('gpt-5', 'max')).toBe('gpt-5 · Max');
    expect(modelChipLabel('gpt-5', undefined)).toBe('gpt-5');
    expect(modelChipLabel(null, undefined)).toBe('Agent’s model');
  });

  it('offers xhigh and max without minimal on a reasoning model', async () => {
    const onChoose = vi.fn();
    renderWithTheme(<ModelChip current="gpt-5" effort="xhigh" models={MODELS} onChoose={onChoose} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    expect(screen.queryByTestId('model-effort-minimal')).toBeNull();
    await userEvent.click(screen.getByTestId('model-effort-max'));
    expect(onChoose).toHaveBeenCalledWith({ name: 'gpt-5', reasoning_effort: 'max' });
  });

  it('shows Always on (disabled) and no Off control for a fixed_on model, and Auto/Off/On for toggle', async () => {
    const { unmount } = renderWithTheme(<ModelChip current="deepseek-r1" effort="auto" models={MODELS} onChoose={vi.fn()} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    expect(screen.getByTestId('model-effort-fixed-on')).toHaveAttribute('aria-disabled', 'true');
    expect(screen.queryByTestId('model-effort-off')).toBeNull();
    unmount();

    const onChoose = vi.fn();
    renderWithTheme(<ModelChip current="qwen3" effort="medium" models={MODELS} onChoose={onChoose} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    expect(screen.queryByTestId('model-effort-xhigh')).toBeNull();
    await userEvent.click(screen.getByTestId('model-effort-off'));
    expect(onChoose).toHaveBeenCalledWith({ name: 'qwen3', reasoning_effort: 'off' });
  });

  it('shows auto and off, and hands either back unchanged (ADR-0038)', async () => {
    expect(modelChipLabel('qwen3.5', 'auto')).toBe('qwen3.5 · Auto');
    expect(modelChipLabel('qwen3.5', 'off')).toBe('qwen3.5 · No reasoning');
    const onChoose = vi.fn();
    renderWithTheme(<ModelChip current="gpt-5" effort="auto" models={MODELS} onChoose={onChoose} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    await userEvent.click(screen.getByTestId('model-effort-off'));
    expect(onChoose).toHaveBeenCalledWith({ name: 'gpt-5', reasoning_effort: 'off' });
  });

  it('offers the project’s chat models and hands back the one picked', async () => {
    const onChoose = vi.fn();
    renderWithTheme(<ModelChip current="gpt-5" models={MODELS} onChoose={onChoose} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    const menu = screen.getByRole('menu');
    expect(within(menu).getByRole('menuitem', { name: /gpt-4o-mini/ })).toBeInTheDocument();
    await userEvent.click(within(menu).getByRole('menuitem', { name: /gpt-4o-mini/ }));
    expect(onChoose).toHaveBeenCalledWith({ name: 'gpt-4o-mini' });
  });

  it('offers a reasoning effort only for a model that supports reasoning', async () => {
    const onChoose = vi.fn();
    const { unmount } = renderWithTheme(<ModelChip current="gpt-5" effort="low" models={MODELS} onChoose={onChoose} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    expect(screen.getByText('Reasoning effort')).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('model-effort-high'));
    expect(onChoose).toHaveBeenCalledWith({ name: 'gpt-5', reasoning_effort: 'high' });
    unmount();

    renderWithTheme(<ModelChip current="gpt-4o-mini" models={MODELS} onChoose={vi.fn()} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    expect(screen.queryByText('Reasoning effort')).toBeNull();
    expect(screen.queryByTestId('model-effort-high')).toBeNull();
  });

  it('says so when the project lists no models', async () => {
    renderWithTheme(<ModelChip current={null} models={[]} onChoose={vi.fn()} />);
    await userEvent.click(screen.getByTestId('model-chip'));
    expect(screen.getByRole('menuitem', { name: 'No other models in this project' })).toHaveAttribute('aria-disabled', 'true');
  });
});
