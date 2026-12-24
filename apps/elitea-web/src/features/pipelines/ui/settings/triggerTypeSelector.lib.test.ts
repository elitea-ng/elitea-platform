import { act, renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { computeHasInteractiveElements } from '@/shared/lib/pipelineInteractive';

import type { UsePipelineTriggersResult } from '../../api/usePipelineTriggers';
import {
  TRIGGER_TYPES,
  type ConfiguredTriggerKinds,
  buildTriggerTooltip,
  buildTriggerList,
  currentTriggerKind,
  useAutoResetTriggerOnInteractive,
  useTriggerActions,
} from './triggerTypeSelector.lib';

describe('computeHasInteractiveElements', () => {
  it('returns false for undefined instructions', () => {
    expect(computeHasInteractiveElements(undefined)).toBe(false);
  });

  it('returns false for unparsable YAML', () => {
    expect(computeHasInteractiveElements('{{{not: valid: yaml')).toBe(false);
  });

  it('returns false when the parsed YAML is a literal null document (parses successfully, but falsy — distinct from the parse-failure catch branch)', () => {
    expect(computeHasInteractiveElements('null')).toBe(false);
  });

  it('returns false when there are no interactive nodes or interrupts', () => {
    expect(computeHasInteractiveElements('nodes:\n  - id: a\n    type: agent\n')).toBe(false);
  });

  it('returns true when a node has an interactive type (hitl)', () => {
    expect(computeHasInteractiveElements('nodes:\n  - id: a\n    type: hitl\n')).toBe(true);
  });

  it('returns true when a node has an interactive type (printer)', () => {
    expect(computeHasInteractiveElements('nodes:\n  - id: a\n    type: printer\n')).toBe(true);
  });

  it('returns true when interrupt_before is non-empty', () => {
    expect(computeHasInteractiveElements('nodes: []\ninterrupt_before:\n  - a\n')).toBe(true);
  });

  it('returns true when interrupt_after is non-empty', () => {
    expect(computeHasInteractiveElements('nodes: []\ninterrupt_after:\n  - a\n')).toBe(true);
  });
});

const NONE = { hasSchedule: false, hasWebhook: false, hasLegacyWebhook: false };

describe('currentTriggerKind', () => {
  it('reads Chat Message as the absence of every facility', () => {
    expect(currentTriggerKind(NONE)).toBe(TRIGGER_TYPES.chat_message);
  });

  it('shows the schedule when only a schedule exists', () => {
    expect(currentTriggerKind({ ...NONE, hasSchedule: true })).toBe(TRIGGER_TYPES.schedule);
  });

  it('shows the webhook when the version has a webhook', () => {
    expect(currentTriggerKind({ ...NONE, hasWebhook: true })).toBe(TRIGGER_TYPES.webhook);
  });

  it('shows the webhook when only the old trigger is left, which ends at the switch', () => {
    expect(currentTriggerKind({ ...NONE, hasLegacyWebhook: true })).toBe(TRIGGER_TYPES.webhook);
  });

  /** Both CAN exist — the backend has two independent facilities — and the single-valued control shows the one that starts runs by itself. The other is still listed. */
  it('prefers the schedule when both exist', () => {
    expect(currentTriggerKind({ ...NONE, hasSchedule: true, hasWebhook: true })).toBe(TRIGGER_TYPES.schedule);
  });
});

describe('buildTriggerList', () => {
  const noWebhook = { webhookCount: 0, hasLegacyWebhook: false };

  it('lists nothing when neither facility is configured', () => {
    expect(buildTriggerList({ hasSchedule: false, cron: undefined, ...noWebhook })).toEqual([]);
  });

  it('lists both kinds, schedule first, each with its own detail', () => {
    expect(buildTriggerList({ hasSchedule: true, cron: '0 9 * * 1', webhookCount: 2, hasLegacyWebhook: false })).toEqual([
      { kind: 'schedule', label: 'Schedule', detail: '0 9 * * 1' },
      { kind: 'webhook', label: 'Webhook', detail: '2 webhook(s)' },
    ]);
  });

  it('says that the old trigger ends at the switch', () => {
    expect(buildTriggerList({ hasSchedule: false, cron: undefined, webhookCount: 1, hasLegacyWebhook: true })).toEqual([
      { kind: 'webhook', label: 'Webhook', detail: '1 webhook(s), old trigger, ends at the switch' },
    ]);
  });

  it('renders an empty detail rather than "undefined" when the backend omits the field', () => {
    expect(buildTriggerList({ hasSchedule: true, cron: undefined, ...noWebhook })).toEqual([
      { kind: 'schedule', label: 'Schedule', detail: '' },
    ]);
  });
});

describe('buildTriggerTooltip', () => {
  it('returns just the base tooltip when there are no interactive elements', () => {
    const tooltip = buildTriggerTooltip(false);
    expect(tooltip).toContain('Choose how this pipeline is triggered.');
    expect(tooltip).not.toContain('Note:');
  });

  it('appends the interactive-elements note when there are interactive elements', () => {
    const tooltip = buildTriggerTooltip(true);
    expect(tooltip).toContain('Choose how this pipeline is triggered.');
    expect(tooltip).toContain('Note: This pipeline contains HITL, Printer nodes, or interrupts');
  });
});

describe('useAutoResetTriggerOnInteractive', () => {
  function setup(overrides: Partial<Parameters<typeof useAutoResetTriggerOnInteractive>[0]> = {}) {
    const removeAll = vi.fn().mockResolvedValue(undefined);
    const onNotifySuccess = vi.fn();
    const onNotifyError = vi.fn();
    const initialProps = {
      hasInteractiveElements: false,
      kinds: NONE,
      removeAll,
      onNotifySuccess,
      onNotifyError,
      ...overrides,
    };
    const rendered = renderHook((props: typeof initialProps) => useAutoResetTriggerOnInteractive(props), { initialProps });
    return { ...rendered, removeAll, onNotifySuccess, onNotifyError, initialProps };
  }

  it('does nothing when it was already interactive on mount (no true transition edge)', () => {
    const { removeAll } = setup({ hasInteractiveElements: true, kinds: { ...NONE, hasSchedule: true } });
    expect(removeAll).not.toHaveBeenCalled();
  });

  it('does nothing on a transition to interactive when nothing unattended is configured', () => {
    const { rerender, removeAll, initialProps } = setup();
    rerender({ ...initialProps, hasInteractiveElements: true });
    expect(removeAll).not.toHaveBeenCalled();
  });

  it('removes a configured schedule and reports success when the graph becomes interactive', async () => {
    const { rerender, removeAll, onNotifySuccess, onNotifyError, initialProps } = setup({
      kinds: { ...NONE, hasSchedule: true },
    });

    await act(async () => {
      rerender({ ...initialProps, hasInteractiveElements: true });
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(removeAll).toHaveBeenCalledOnce();
    expect(onNotifySuccess).toHaveBeenCalledWith(
      'Trigger reset to Chat Message (pipeline now contains interactive elements)',
    );
    expect(onNotifyError).not.toHaveBeenCalled();
  });

  it('removes the old trigger too', async () => {
    const { rerender, removeAll, initialProps } = setup({ kinds: { ...NONE, hasLegacyWebhook: true } });

    await act(async () => {
      rerender({ ...initialProps, hasInteractiveElements: true });
      await Promise.resolve();
    });

    expect(removeAll).toHaveBeenCalledOnce();
  });

  /** A webhook belongs to its owner and is revoked by them; a graph that becomes interactive never revokes one. */
  it('leaves the webhooks of the version alone', async () => {
    const { rerender, removeAll, initialProps } = setup({ kinds: { ...NONE, hasWebhook: true } });

    await act(async () => {
      rerender({ ...initialProps, hasInteractiveElements: true });
      await Promise.resolve();
    });

    expect(removeAll).not.toHaveBeenCalled();
  });

  it('tells the person when the graph becomes interactive while a webhook exists', async () => {
    const { rerender, initialProps, onNotifyError } = setup({ kinds: { ...NONE, hasWebhook: true } });

    await act(async () => {
      rerender({ ...initialProps, hasInteractiveElements: true });
      await Promise.resolve();
    });

    expect(onNotifyError).toHaveBeenCalledWith(expect.stringContaining('still has webhooks'));
  });

  it('reports an error when the removal fails', async () => {
    const removeAll = vi.fn().mockRejectedValue(new Error('boom'));
    const onNotifyError = vi.fn();
    const onNotifySuccess = vi.fn();
    const initialProps = {
      hasInteractiveElements: false,
      kinds: { ...NONE, hasSchedule: true },
      removeAll,
      onNotifySuccess,
      onNotifyError,
    };
    const { rerender } = renderHook((props: typeof initialProps) => useAutoResetTriggerOnInteractive(props), { initialProps });

    await act(async () => {
      rerender({ ...initialProps, hasInteractiveElements: true });
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(onNotifyError).toHaveBeenCalledWith('Failed to reset trigger');
    expect(onNotifySuccess).not.toHaveBeenCalled();
  });
});

describe('useTriggerActions', () => {
  function makeTriggers(overrides: Partial<UsePipelineTriggersResult> = {}) {
    return {
      schedule: undefined,
      webhook: undefined,
      isFetching: false,
      saveSchedule: vi.fn().mockResolvedValue(undefined),
      removeSchedule: vi.fn().mockResolvedValue(undefined),
      removeWebhook: vi.fn().mockResolvedValue(undefined),
      ...overrides,
    } as unknown as UsePipelineTriggersResult;
  }

  function setup(options: { triggers?: UsePipelineTriggersResult; kinds?: ConfiguredTriggerKinds } = {}) {
    const triggers = options.triggers ?? makeTriggers();
    const setIsUpdating = vi.fn();
    const setIsScheduleModalOpen = vi.fn();
    const setIsWebhookModalOpen = vi.fn();
    const onNotifySuccess = vi.fn();
    const onNotifyError = vi.fn();
    const args = {
      triggers,
      kinds: options.kinds ?? NONE,
      setIsUpdating,
      setIsScheduleModalOpen,
      setIsWebhookModalOpen,
      onNotifySuccess,
      onNotifyError,
    };
    const { result } = renderHook(() => useTriggerActions(args));
    return { result, triggers, setIsUpdating, setIsScheduleModalOpen, setIsWebhookModalOpen, onNotifySuccess, onNotifyError };
  }

  describe('handleTriggerTypeChange', () => {
    it('opens the schedule modal (writing nothing) for schedule', async () => {
      const { result, triggers, setIsScheduleModalOpen } = setup();
      await result.current.handleTriggerTypeChange(TRIGGER_TYPES.schedule);
      expect(setIsScheduleModalOpen).toHaveBeenCalledWith(true);
      expect(triggers.saveSchedule).not.toHaveBeenCalled();
    });

    /** The old route no longer makes a trigger (409 webhook_legacy_create_refused): choosing Webhook opens the window of the webhook routes and writes nothing itself. */
    it('opens the Webhooks window and writes nothing for webhook', async () => {
      const { result, triggers, setIsUpdating, setIsWebhookModalOpen } = setup();
      await result.current.handleTriggerTypeChange(TRIGGER_TYPES.webhook);
      expect(setIsWebhookModalOpen).toHaveBeenCalledWith(true);
      expect(triggers.removeWebhook).not.toHaveBeenCalled();
      expect(triggers.saveSchedule).not.toHaveBeenCalled();
      expect(setIsUpdating).not.toHaveBeenCalled();
    });

    it('removes the schedule and the old trigger when Chat Message is chosen', async () => {
      const { result, triggers, onNotifySuccess } = setup({ kinds: { hasSchedule: true, hasWebhook: false, hasLegacyWebhook: true } });
      await result.current.handleTriggerTypeChange(TRIGGER_TYPES.chat_message);
      expect(triggers.removeSchedule).toHaveBeenCalledOnce();
      expect(triggers.removeWebhook).toHaveBeenCalledOnce();
      expect(onNotifySuccess).toHaveBeenCalledWith('Trigger updated to Chat Message');
    });

    /** A webhook belongs to its owner: choosing Chat Message must not revoke one as a side effect. */
    it('revokes nothing and opens the Webhooks window when the version still has webhooks', async () => {
      const { result, triggers, setIsWebhookModalOpen, onNotifyError, onNotifySuccess } = setup({
        kinds: { hasSchedule: true, hasWebhook: true, hasLegacyWebhook: true },
      });
      await result.current.handleTriggerTypeChange(TRIGGER_TYPES.chat_message);
      expect(triggers.removeSchedule).not.toHaveBeenCalled();
      expect(triggers.removeWebhook).not.toHaveBeenCalled();
      expect(setIsWebhookModalOpen).toHaveBeenCalledWith(true);
      expect(onNotifyError).toHaveBeenCalledWith('This version still has webhooks. Revoke them in the Webhooks window first.');
      expect(onNotifySuccess).not.toHaveBeenCalled();
    });

    it('reports the backend error text when the removal fails', async () => {
      const triggers = makeTriggers({ removeSchedule: vi.fn().mockRejectedValue(new Error('version is locked')) });
      const { result, onNotifyError } = setup({ triggers, kinds: { ...NONE, hasSchedule: true } });
      await result.current.handleTriggerTypeChange(TRIGGER_TYPES.chat_message);
      expect(onNotifyError).toHaveBeenCalledWith('version is locked');
    });
  });

  describe('handleScheduleSubmit', () => {
    it('saves the cron expression, reports success, and tracks isUpdating', async () => {
      const { result, triggers, setIsUpdating, onNotifySuccess } = setup();
      await result.current.handleScheduleSubmit('0 9 * * 1');
      expect(triggers.saveSchedule).toHaveBeenCalledWith('0 9 * * 1', undefined, undefined);
      expect(onNotifySuccess).toHaveBeenCalledWith('Schedule configured successfully');
      expect(setIsUpdating).toHaveBeenCalledWith(true);
      expect(setIsUpdating).toHaveBeenLastCalledWith(false);
    });

    it('reports the backend error text when the save fails, and still clears isUpdating', async () => {
      const triggers = makeTriggers({ saveSchedule: vi.fn().mockRejectedValue(new Error('invalid cron expression')) });
      const { result, setIsUpdating, onNotifyError } = setup({ triggers });
      await result.current.handleScheduleSubmit('0 9 * * 1');
      expect(onNotifyError).toHaveBeenCalledWith('invalid cron expression');
      expect(setIsUpdating).toHaveBeenCalledWith(true);
      expect(setIsUpdating).toHaveBeenLastCalledWith(false);
    });
  });

  describe('handleDeleteSchedule', () => {
    it('deletes the schedule alone', async () => {
      const { result, triggers, onNotifySuccess } = setup({ kinds: { hasSchedule: true, hasWebhook: true, hasLegacyWebhook: true } });
      await result.current.handleDeleteSchedule();
      expect(triggers.removeSchedule).toHaveBeenCalledOnce();
      expect(triggers.removeWebhook).not.toHaveBeenCalled();
      expect(onNotifySuccess).toHaveBeenCalledWith('Schedule removed');
    });

    it('reports the backend error text when a delete fails', async () => {
      const triggers = makeTriggers({ removeSchedule: vi.fn().mockRejectedValue(new Error('already removed')) });
      const { result, onNotifyError } = setup({ triggers, kinds: { ...NONE, hasSchedule: true } });
      await result.current.handleDeleteSchedule();
      expect(onNotifyError).toHaveBeenCalledWith('already removed');
    });
  });

  describe('removeAll', () => {
    it('touches only the facilities that exist', async () => {
      const { result, triggers } = setup();
      await result.current.removeAll();
      expect(triggers.removeSchedule).not.toHaveBeenCalled();
      expect(triggers.removeWebhook).not.toHaveBeenCalled();
    });
  });
});
