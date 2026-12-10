import { REDACTED, redact } from '@/lib/log';

describe('redact', () => {
  it('removes a v2 personal access token with its prefix and id', () => {
    expect(redact('token elitea_pat_42_q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2- refused')).toBe(
      `token ${REDACTED} refused`,
    );
    expect(redact('cut elitea_pat_7_Ab3')).toBe(`cut ${REDACTED}`);
  });
});
