import { describe, expect, it } from 'vitest';

import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';

import { securitySignalTarget } from './securitySignal';

const SIGNAL = '0b6f3c1e-2a4d-4e8f-9c10-7d5a3b2e1f00';
const routed = { ...SECURITY_SIGNALS_CONSOLE, available: true, detail: true };
const unrouted = { ...SECURITY_SIGNALS_CONSOLE, available: false, detail: false };
const central = { kind: 'signal', signalId: SIGNAL, linkScope: 'central', link: `/security/signals/${SIGNAL}?scope=central` };

describe('the target of a security_signal row', () => {
  it('has no console link while the console page is not routed', () => {
    expect(securitySignalTarget(central, unrouted)).toEqual({ kind: 'none' });
    expect(securitySignalTarget({ kind: 'more_signals', linkScope: 'central', link: '/security/signals?scope=central' }, unrouted)).toEqual({ kind: 'none' });
  });

  // E5.4a (issue 2406) routes one signal's page: a bell row opens the signal.
  it('opens the signal in this build', () => {
    expect(SECURITY_SIGNALS_CONSOLE).toMatchObject({ available: true, detail: true });
    expect(securitySignalTarget(central)).toEqual({ kind: 'console', href: `/console/security/signals/${SIGNAL}` });
  });

  it('opens the Overview for a signal while the detail is not routed', () => {
    const overviewOnly = { ...SECURITY_SIGNALS_CONSOLE, available: true, detail: false };
    expect(securitySignalTarget(central, overviewOnly)).toEqual({ kind: 'console', href: '/console/security/signals' });
  });

  it('opens the signal, or the list for the notice, once the page is routed', () => {
    expect(securitySignalTarget(central, routed)).toEqual({ kind: 'console', href: `/console/security/signals/${SIGNAL}` });
    expect(securitySignalTarget({ kind: 'more_signals', linkScope: 'central', link: '/security/signals?scope=central' }, routed)).toEqual({ kind: 'console', href: '/console/security/signals' });
  });

  it('never links a project user, a missing link or an id that is not a UUID', () => {
    expect(securitySignalTarget({ ...central, linkScope: 'project', link: `/security/signals/${SIGNAL}?scope=project&project=9` }, routed)).toEqual({ kind: 'project', path: '/settings/security' });
    const project = '11111111-2222-4333-8444-555555555555';
    expect(securitySignalTarget({ ...central, linkScope: 'project', link: `/security/signals/${SIGNAL}?scope=project&project=${project}` }, routed)).toEqual({ kind: 'project', path: `/settings/security?project_id=${project}` });
    expect(securitySignalTarget({ ...central, linkScope: 'project', projectId: project, link: `/security/signals/${SIGNAL}?scope=project` }, routed)).toEqual({ kind: 'project', path: `/settings/security?project_id=${project}` });
    expect(securitySignalTarget({ ...central, link: null }, routed)).toEqual({ kind: 'none' });
    expect(securitySignalTarget({ ...central, signalId: '../../evil' }, routed)).toEqual({ kind: 'none' });
    expect(securitySignalTarget(undefined, routed)).toEqual({ kind: 'none' });
  });
});
