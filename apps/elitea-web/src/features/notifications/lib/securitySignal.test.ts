import { describe, expect, it } from 'vitest';

import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';

import { securitySignalTarget, securitySignalText } from './securitySignal';

const SIGNAL = '0b6f3c1e-2a4d-4e8f-9c10-7d5a3b2e1f00';
const routed = { ...SECURITY_SIGNALS_CONSOLE, available: true, detail: true };
const unrouted = { ...SECURITY_SIGNALS_CONSOLE, available: false, detail: false };
const central = { kind: 'signal', signalId: SIGNAL, linkScope: 'central', link: `/security/signals/${SIGNAL}?scope=central` };

describe('the target of a security_signal row', () => {
  it('has no console link while the console page is not routed', () => {
    expect(securitySignalTarget(central, unrouted)).toEqual({ kind: 'none' });
    expect(securitySignalTarget({ kind: 'more_signals', linkScope: 'central', link: '/security/signals?scope=central' }, unrouted)).toEqual({ kind: 'none' });
  });

  // E5.3 (issue 2405) routes the Overview and not one signal's page, so this
  // build's bell opens the Overview. E5.4a (issue 2406) routes the detail,
  // sets `detail` and changes this expectation to `/security/signals/<id>`.
  it('opens the Overview in this build, never a signal page that is not routed', () => {
    expect(SECURITY_SIGNALS_CONSOLE).toMatchObject({ available: true, detail: false });
    expect(securitySignalTarget(central)).toEqual({ kind: 'console', href: '/admin/app/security/signals' });
  });

  it('opens the Overview for a signal while the detail is not routed', () => {
    const overviewOnly = { ...SECURITY_SIGNALS_CONSOLE, available: true, detail: false };
    expect(securitySignalTarget(central, overviewOnly)).toEqual({ kind: 'console', href: '/admin/app/security/signals' });
  });

  it('opens the signal, or the list for the notice, once the page is routed', () => {
    expect(securitySignalTarget(central, routed)).toEqual({ kind: 'console', href: `/admin/app/security/signals/${SIGNAL}` });
    expect(securitySignalTarget({ kind: 'more_signals', linkScope: 'central', link: '/security/signals?scope=central' }, routed)).toEqual({ kind: 'console', href: '/admin/app/security/signals' });
  });

  it('never links a project user, a missing link or an id that is not a UUID', () => {
    expect(securitySignalTarget({ ...central, linkScope: 'project', link: `/security/signals/${SIGNAL}?scope=project&project=9` }, routed)).toEqual({ kind: 'none' });
    expect(securitySignalTarget({ ...central, link: null }, routed)).toEqual({ kind: 'none' });
    expect(securitySignalTarget({ ...central, signalId: '../../evil' }, routed)).toEqual({ kind: 'none' });
    expect(securitySignalTarget(undefined, routed)).toEqual({ kind: 'none' });
  });
});

describe('the text of a security_signal row', () => {
  it.each([
    ['critical', 'Critical security signal'],
    ['high', 'High security signal'],
    ['medium', 'Medium security signal'],
    [undefined, 'Security signal'],
  ])('%s reads "%s"', (severity, title) => {
    expect(securitySignalText({ ...(severity === undefined ? {} : { severity }), message: 'm' })).toEqual({ title, body: 'm' });
  });
});
