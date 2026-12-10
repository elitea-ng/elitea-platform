import { redirectSystemPath } from '@/app/+native-intent';

const ID = '5c6d7e8f-9a0b-4c1d-8e2f-3a4b5c6d7e8f';

describe('+native-intent: security signal links (ADR-0058 E5.16)', () => {
  it('opens the signal screen for elitea://security/signals/<id>?scope=central', () => {
    expect(redirectSystemPath({ path: `elitea://security/signals/${ID}?scope=central`, initial: false })).toBe(`/security-signals/${ID}?scope=central`);
  });

  it('keeps the project scope, and takes the bare path the router hands over', () => {
    expect(redirectSystemPath({ path: `/security/signals/${ID}?scope=project&project=7`, initial: true })).toBe(
      `/security-signals/${ID}?scope=project&project=7`,
    );
  });

  it('opens the inbox for the "more signals" list link, a scope it cannot read or an id that is not one', () => {
    expect(redirectSystemPath({ path: 'elitea://security/signals?scope=central', initial: false })).toBe('/notifications');
    expect(redirectSystemPath({ path: `elitea://security/signals/${ID}?scope=none`, initial: false })).toBe('/notifications');
    expect(redirectSystemPath({ path: `elitea://security/signals/${ID}?scope=project&project=x`, initial: false })).toBe('/notifications');
    expect(redirectSystemPath({ path: 'elitea://security/signals/../../c/1?scope=central', initial: false })).toBe('/notifications');
  });

  it('ignores a link of another app scheme', () => {
    expect(redirectSystemPath({ path: `evil://security/signals/${ID}?scope=central`, initial: false })).toBe(`evil://security/signals/${ID}?scope=central`);
  });
});
