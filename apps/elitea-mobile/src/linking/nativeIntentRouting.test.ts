import { redirectSystemPath } from '@/app/+native-intent';
import { gid } from '@/test/ids';

const ID = '5c6d7e8f-9a0b-4c1d-8e2f-3a4b5c6d7e8f';

describe('redirectSystemPath (+native-intent): security signal links (ADR-0058 E5.16)', () => {
  it('opens the signal screen for elitea://security/signals/<id>?scope=central', () => {
    expect(redirectSystemPath({ path: `elitea://security/signals/${ID}?scope=central`, initial: false })).toBe(`/security-signals/${ID}?scope=central`);
  });

  it('keeps the project scope, and takes the bare path the router hands over', () => {
    expect(redirectSystemPath({ path: `/security/signals/${ID}?scope=project&project=${gid(7)}`, initial: true })).toBe(
      `/security-signals/${ID}?scope=project&project=${gid(7)}`,
    );
  });

  it('opens the inbox for the "more signals" list link, a scope it cannot read or an id that is not one', () => {
    expect(redirectSystemPath({ path: 'elitea://security/signals?scope=central', initial: false })).toBe('/notifications');
    expect(redirectSystemPath({ path: `elitea://security/signals/${ID}?scope=none`, initial: false })).toBe('/notifications');
    expect(redirectSystemPath({ path: `elitea://security/signals/${ID}?scope=project&project=x`, initial: false })).toBe('/notifications');
    // A link saved with an old project number is an unknown project: the inbox, never another project.
    expect(redirectSystemPath({ path: `elitea://security/signals/${ID}?scope=project&project=7`, initial: false })).toBe('/notifications');
    expect(redirectSystemPath({ path: 'elitea://security/signals/../../c/1?scope=central', initial: false })).toBe('/notifications');
  });

  it('sends a dot segment, an encoded dot or slash, or an extra segment under security/signals to the inbox, never through', () => {
    for (const path of [
      `elitea://security/signals/%2e%2e/c/1?scope=central`,
      `elitea://security/signals/%2E%2E?scope=central`,
      `elitea://security/signals/./${ID}?scope=central`,
      `elitea://security/signals/${ID}/extra?scope=central`,
      `elitea://security/signals/${ID}%2F..%2Fc%2F1?scope=central`,
      `elitea://security%2Fsignals%2F..%2Fc%2F1?scope=central`,
      `elitea://security/../c/1`,
      `/security/signals/..%2Fsettings?scope=central`,
    ]) {
      expect(redirectSystemPath({ path, initial: false })).toBe('/notifications');
    }
  });

  it('sends a dot segment or an encoded slash in a surface or Marketplace link to its safe default', () => {
    expect(redirectSystemPath({ path: 'elitea://surface%2F..%2Fc%2F1', initial: false })).toBe('/');
    expect(redirectSystemPath({ path: 'elitea://surface/c/%2e%2e', initial: false })).toBe('/');
    expect(redirectSystemPath({ path: 'elitea://surface/../c/1', initial: false })).toBe('/');
    expect(redirectSystemPath({ path: 'elitea://marketplace%2F..%2Fc%2F1', initial: false })).toBe('/discover');
    expect(redirectSystemPath({ path: 'elitea://marketplace/agents/%2e%2e', initial: false })).toBe('/discover');
    // A trailing segment after a valid id still opens the agent, as before.
    expect(redirectSystemPath({ path: `elitea://marketplace/agents/${gid(42)}/extra`, initial: false })).toBe(`/discover/${gid(42)}`);
    expect(redirectSystemPath({ path: `elitea://marketplace/agents/${gid(42)}/`, initial: false })).toBe(`/discover/${gid(42)}`);
    expect(redirectSystemPath({ path: 'elitea://agents-hub/..?agentId=7', initial: false })).toBe('/discover');
  });

  it('ignores a link of another app scheme', () => {
    expect(redirectSystemPath({ path: `evil://security/signals/${ID}?scope=central`, initial: false })).toBe(`evil://security/signals/${ID}?scope=central`);
  });
});
