import { describe, expect, it } from 'vitest';

import en from './en.json';
import { ADMIN_OMITTED_PREFIXES, omitPrefixes, omittedPrefixIn } from './targetCatalogue';

describe('omitPrefixes', () => {
  it('leaves out the keys under a prefix and keeps a neighbour with a longer name', () => {
    const flat = { 'features.agents.a': 'A', 'features.agentsList.b': 'B', 'pages.admin.c': 'C' };
    expect(omitPrefixes(flat, ['features.agents'])).toEqual({ 'features.agentsList.b': 'B', 'pages.admin.c': 'C' });
  });

  it('names only groups that exist, and keeps every admin text', () => {
    const flat: Record<string, string> = en;
    for (const prefix of ADMIN_OMITTED_PREFIXES) {
      expect(Object.keys(flat).some((key) => key.startsWith(`${prefix}.`)), prefix).toBe(true);
    }
    const isAdmin = (key: string): boolean => key.startsWith('pages.admin.');
    const kept = Object.keys(omitPrefixes(flat, ADMIN_OMITTED_PREFIXES));
    expect(kept.filter(isAdmin)).toEqual(Object.keys(flat).filter(isAdmin));
  });
});

describe('omittedPrefixIn', () => {
  const prefixes = ['features.agents'];

  it.each([
    ["t('features.agents.title', 'Title')"],
    ['t(`features.agents.${key}`, key)'],
    ["const PREFIX = 'features.agents';"],
  ])('finds the group in %s', (code) => {
    expect(omittedPrefixIn(code, prefixes)).toBe('features.agents');
  });

  it.each([
    ["t('features.agentsList.title', 'Title')"],
    ["from '@/features/agents'"],
    ["// see 'features.agents.title'"],
    ['/**\n * the source strings (`features.agents.\n * title`)\n */'],
  ])('lets %s pass', (code) => {
    expect(omittedPrefixIn(code, prefixes)).toBeUndefined();
  });

  it('finds the group in code below a comment that names it', () => {
    expect(omittedPrefixIn("// 'features.agents.title'\nt('features.agents.title', 'Title')", prefixes)).toBe(
      'features.agents',
    );
  });
});
