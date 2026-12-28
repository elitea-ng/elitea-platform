/**
 * The desktop reporter's level source (E9.13 #2705): the device management
 * can change the managed level while the app runs, so the host's
 * `telemetry_level` is read again whenever the window regains focus.
 */
import { describe, expect, it, vi } from 'vitest';

import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { configureClientTelemetry, pauseClientTelemetry, reportClientError } from './runtime';

describe('the desktop reporter level', () => {
  it('follows a managed level changed while the app runs', async () => {
    let level = 'errors';
    const mirrored: unknown[] = [];
    const invoke = vi.fn((command: string, args?: Record<string, unknown>) => {
      if (command === 'telemetry_level') return Promise.resolve({ level, locked: 'managed' });
      if (command === 'telemetry_webview_error') mirrored.push(args?.['report']);
      return Promise.resolve(null);
    }) as unknown as HostInvoke;
    configureClientTelemetry({ invoke, platform: 'macos' });
    await vi.waitFor(() => expect(invoke).toHaveBeenCalledWith('telemetry_level'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    reportClientError(new TypeError('first'), { source: 'boundary' });
    expect(mirrored).toHaveLength(1);

    // The profile now says off: the next focus reads it, and nothing more is reported.
    level = 'off';
    window.dispatchEvent(new Event('focus'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    reportClientError(new RangeError('second'), { source: 'boundary' });
    expect(mirrored).toHaveLength(1);

    // A paused session stays off whatever a focus answers.
    level = 'errors';
    pauseClientTelemetry();
    window.dispatchEvent(new Event('focus'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    reportClientError(new SyntaxError('third'), { source: 'boundary' });
    expect(mirrored).toHaveLength(1);
  });
});

describe('an error before the level is known', () => {
  /** A fresh page (one reporter for each) whose host answers `telemetry_level` when the test says so. */
  async function slowPage() {
    vi.resetModules();
    const runtime = await import('./runtime');
    const mirrored: unknown[] = [];
    let answer: (value: { level: string }) => void = () => undefined;
    const invoke = ((command: string, args?: Record<string, unknown>) => {
      if (command === 'telemetry_level') return new Promise((resolve) => (answer = resolve));
      if (command === 'telemetry_webview_error') mirrored.push(args?.['report']);
      return Promise.resolve(null);
    }) as unknown as HostInvoke;
    runtime.configureClientTelemetry({ invoke, platform: 'macos' });
    const settle = async (level: string) => {
      answer({ level });
      await new Promise((resolve) => setTimeout(resolve, 0));
    };
    return { runtime, mirrored, settle };
  }

  it('is reported once when the level allows it', async () => {
    const page = await slowPage();
    page.runtime.reportClientError(new TypeError('early'), { source: 'boundary' });
    expect(page.mirrored).toHaveLength(0);
    await page.settle('errors');
    expect(page.mirrored).toMatchObject([{ error_class: 'TypeError', message: 'early' }]);
  });

  it('is forgotten when the level is off, also after a later change', async () => {
    const page = await slowPage();
    page.runtime.reportClientError(new TypeError('early'), { source: 'boundary' });
    await page.settle('off');
    page.runtime.applyClientTelemetryLevel('errors');
    expect(page.mirrored).toHaveLength(0);
  });

  it('is forgotten when the session ends first', async () => {
    const page = await slowPage();
    page.runtime.reportClientError(new TypeError('early'), { source: 'boundary' });
    page.runtime.pauseClientTelemetry();
    await page.settle('errors');
    expect(page.mirrored).toHaveLength(0);
  });
});
