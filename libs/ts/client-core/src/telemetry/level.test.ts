import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { TELEMETRY_LEVELS, TELEMETRY_POLICIES, resolveTelemetryLevel, type EffectiveTelemetryLevel, type ResolvedTelemetryLevel } from './index';

const CHOICES: readonly (EffectiveTelemetryLevel | undefined)[] = [undefined, 'off', 'errors', 'errors_and_performance'];
const MANAGED: readonly (EffectiveTelemetryLevel | undefined)[] = [undefined, 'off', 'errors', 'errors_and_performance'];

/** The order the issue decides, written out case by case. */
function expected(
  policy: string,
  level: 'errors' | 'errors_and_performance',
  choice: EffectiveTelemetryLevel | undefined,
  managed: EffectiveTelemetryLevel | undefined,
): ResolvedTelemetryLevel {
  switch (policy) {
    case 'forbidden':
      return { level: 'off', control: 'hidden', reason: 'forbidden' };
    case 'required':
      return { level, control: 'hidden', reason: 'required' };
    default:
      break;
  }
  if (managed !== undefined) return { level: managed, control: 'hidden', reason: 'managed' };
  if (choice === 'off') return { level: 'off', control: 'visible' };
  if (choice === 'errors') return { level: 'errors', control: 'visible' };
  if (choice === 'errors_and_performance') return { level, control: 'visible' };
  return { level: policy === 'default_on' ? level : 'off', control: 'visible' };
}

describe('resolveTelemetryLevel', () => {
  it('covers every policy, level, choice and managed level', () => {
    let count = 0;
    for (const policy of TELEMETRY_POLICIES) {
      for (const level of TELEMETRY_LEVELS) {
        for (const userChoice of CHOICES) {
          for (const managedLevel of MANAGED) {
            const got = resolveTelemetryLevel({ policy: { policy, level }, userChoice, managedLevel });
            assert.deepStrictEqual(got, expected(policy, level, userChoice, managedLevel), JSON.stringify({ policy, level, userChoice, managedLevel }));
            count += 1;
          }
        }
      }
    }
    assert.equal(count, 4 * 2 * 4 * 4);
  });

  it('forbidden beats a managed level and the person', () => {
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'forbidden', level: 'errors' }, userChoice: 'errors', managedLevel: 'errors_and_performance' }), {
      level: 'off',
      control: 'hidden',
      reason: 'forbidden',
    });
  });

  it('required beats a managed off and the person', () => {
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'required', level: 'errors' }, userChoice: 'off', managedLevel: 'off' }), {
      level: 'errors',
      control: 'hidden',
      reason: 'required',
    });
  });

  it('a managed level beats the person under default_on and default_off', () => {
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'default_on', level: 'errors' }, userChoice: 'errors', managedLevel: 'off' }), {
      level: 'off',
      control: 'hidden',
      reason: 'managed',
    });
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'default_off', level: 'errors' }, managedLevel: 'errors' }), {
      level: 'errors',
      control: 'hidden',
      reason: 'managed',
    });
  });

  it('the defaults apply until the person chooses', () => {
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'default_on', level: 'errors' } }), { level: 'errors', control: 'visible' });
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'default_off', level: 'errors' }, userChoice: null }), { level: 'off', control: 'visible' });
  });

  it('the person cannot go above the policy level', () => {
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'default_off', level: 'errors' }, userChoice: 'errors_and_performance' }), {
      level: 'errors',
      control: 'visible',
    });
  });

  it('reads a missing or unknown policy as forbidden and an unknown level as errors', () => {
    const forbidden = { level: 'off', control: 'hidden', reason: 'forbidden' };
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: undefined, userChoice: 'errors' }), forbidden);
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: null, managedLevel: 'errors' }), forbidden);
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'Required', level: 'errors' } }), forbidden);
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'required', level: 'everything' } }), {
      level: 'errors',
      control: 'hidden',
      reason: 'required',
    });
    // An unknown managed value is no managed level.
    assert.deepStrictEqual(resolveTelemetryLevel({ policy: { policy: 'default_on', level: 'errors' }, managedLevel: 'loud' }), {
      level: 'errors',
      control: 'visible',
    });
  });
});
