import { describe, expect, it } from 'vitest';

import { secretHostWarnings } from './secretHostWarnings';

const bound = new Map([['JIRA_TOKEN', ['jira.example.com', '*.atlassian.net']]]);

describe('secretHostWarnings', () => {
  it('is silent when every address is on the list', () => {
    expect(
      secretHostWarnings({ base_url: 'https://jira.example.com/', api_key: '{{secret.JIRA_TOKEN}}' }, bound),
    ).toEqual([]);
  });

  // Fails without the warning: nothing told the person the toolkit would be refused.
  it('names the secret and the host it does not allow', () => {
    expect(
      secretHostWarnings({ base_url: 'https://other.example.org', api_key: '{{secret.JIRA_TOKEN}}' }, bound),
    ).toEqual([{ secret: 'JIRA_TOKEN', host: 'other.example.org' }]);
  });

  it('reads a second address of the toolkit, in a nested object', () => {
    const warnings = secretHostWarnings(
      {
        base_url: 'https://jira.example.com',
        oauth: { token_url: 'https://auth.example.org/token' },
        api_key: 'Bearer {{secret.JIRA_TOKEN}}',
      },
      bound,
    );
    expect(warnings).toEqual([{ secret: 'JIRA_TOKEN', host: 'auth.example.org' }]);
  });

  it('reads a host written without a scheme', () => {
    expect(secretHostWarnings({ host: 'db.example.org', password: '{{secret.JIRA_TOKEN}}' }, bound)).toEqual([
      { secret: 'JIRA_TOKEN', host: 'db.example.org' },
    ]);
  });

  it('does not take a header value for an address', () => {
    expect(
      secretHostWarnings({ url: 'https://jira.example.com', headers: { Referer: 'https://x.example.org', A: '{{secret.JIRA_TOKEN}}' } }, bound),
    ).toEqual([]);
  });

  it('says nothing about a secret with no list, or one the toolkit does not use', () => {
    expect(secretHostWarnings({ url: 'https://x.example.org', k: '{{secret.PLAIN}}' }, bound)).toEqual([]);
    expect(secretHostWarnings({ url: 'https://x.example.org' }, bound)).toEqual([]);
    expect(secretHostWarnings({ url: 'https://x.example.org', k: '{{secret.JIRA_TOKEN}}' }, new Map())).toEqual([]);
  });

  it('accepts a sub-domain under a wildcard and refuses the bare domain', () => {
    const wildcard = new Map([['T', ['*.atlassian.net']]]);
    expect(secretHostWarnings({ url: 'https://team.atlassian.net', k: '{{secret.T}}' }, wildcard)).toEqual([]);
    expect(secretHostWarnings({ url: 'https://atlassian.net', k: '{{secret.T}}' }, wildcard)).toEqual([
      { secret: 'T', host: 'atlassian.net' },
    ]);
  });
});
