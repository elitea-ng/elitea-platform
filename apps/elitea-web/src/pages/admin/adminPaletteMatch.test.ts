import { describe, expect, it } from 'vitest';

import { foldText, matchRank, rankMatches } from './adminPaletteMatch';

describe('the palette match', () => {
  it('ignores case and diacritics on both sides', () => {
    expect(foldText('Résumé ÉCOLE')).toBe('resume ecole');
    expect(matchRank('RESUME', 'Résumé templates')).toBe(0);
    expect(matchRank('ecole', 'Grande École')).toBe(1);
    expect(matchRank('café', 'Cafe settings')).toBe(0);
  });

  it('wants every word of the query, in the title or across the title and the details', () => {
    expect(matchRank('budget alerts', 'Budget alerts')).toBe(0);
    expect(matchRank('alerts budget', 'Budget alerts')).toBe(1);
    expect(matchRank('guard email', 'Guardrails', ['email_domain'])).toBe(2);
    expect(matchRank('guard missing', 'Guardrails', ['email_domain'])).toBeNull();
  });

  it('matches nothing for an empty query', () => {
    expect(matchRank('   ', 'Users')).toBeNull();
  });

  it('ranks a title prefix before a title hit before a detail hit, keeping ties in order', () => {
    const items = [
      { title: 'Data retention', extras: ['audit log'] },
      { title: 'Break-glass audit' },
      { title: 'Audit' },
      { title: 'Audit export' },
    ];
    const found = rankMatches('audit', items, (item) => item);
    expect(found.map((item) => item.title)).toEqual(['Audit', 'Audit export', 'Break-glass audit', 'Data retention']);
  });
});
