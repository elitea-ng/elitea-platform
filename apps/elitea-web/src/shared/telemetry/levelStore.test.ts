import { resolveTelemetryLevel } from '@elitea/client-core/telemetry';
import { afterEach, describe, expect, it } from 'vitest';

import { readTelemetryChoice, writeTelemetryChoice } from './levelStore';

afterEach(() => {
  window.localStorage.clear();
});

describe('the web level store (ADR-0058 E9.6)', () => {
  it('has no choice until the person makes one, then keeps it', () => {
    expect(readTelemetryChoice()).toBeNull();
    writeTelemetryChoice('off');
    expect(readTelemetryChoice()).toBe('off');
    writeTelemetryChoice('errors');
    expect(readTelemetryChoice()).toBe('errors');
  });

  it('reads an unknown stored value as no choice', () => {
    window.localStorage.setItem('el.telemetry.level', 'verbose');
    expect(readTelemetryChoice()).toBeNull();
  });

  it('a later change of the policy does not overwrite the person’s choice', () => {
    writeTelemetryChoice('off');
    // The organization turns reporting on by default, then requires it, then forbids it.
    for (const policy of ['default_on', 'required', 'forbidden', 'default_off'] as const) {
      resolveTelemetryLevel({ policy: { policy, level: 'errors' }, userChoice: readTelemetryChoice() });
      expect(readTelemetryChoice(), policy).toBe('off');
    }
    // Back to a policy that lets the person choose: their choice applies as made.
    expect(resolveTelemetryLevel({ policy: { policy: 'default_on', level: 'errors' }, userChoice: readTelemetryChoice() })).toEqual({
      level: 'off',
      control: 'visible',
    });
  });

  it('a choice above a lowered policy level is capped, not rewritten', () => {
    writeTelemetryChoice('errors_and_performance');
    const capped = resolveTelemetryLevel({ policy: { policy: 'default_on', level: 'errors' }, userChoice: readTelemetryChoice() });
    expect(capped.level).toBe('errors');
    expect(readTelemetryChoice()).toBe('errors_and_performance');
    const raised = resolveTelemetryLevel({
      policy: { policy: 'default_on', level: 'errors_and_performance' },
      userChoice: readTelemetryChoice(),
    });
    expect(raised.level).toBe('errors_and_performance');
  });
});
