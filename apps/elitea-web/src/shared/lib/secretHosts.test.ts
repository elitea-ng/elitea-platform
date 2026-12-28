import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';

import { hostListAllows, hostListProblem, normalizeHostEntry, normalizeHostList, splitHostText } from './secretHosts';

interface Vectors {
  entries: { in: string; out?: string; error?: boolean }[];
  matches: { list: string[]; url: string; allowed: boolean }[];
}

const vectors = JSON.parse(
  readFileSync(resolve(process.cwd(), '../../services/elitea-main/internal/secrethosts/testdata/vectors.json'), 'utf8'),
) as Vectors;

describe('the shared vectors of the Go matcher', () => {
  it.each(vectors.entries)('entry $in', (vector) => {
    expect(normalizeHostEntry(vector.in)).toBe(vector.error === true ? null : (vector.out ?? null));
  });

  it.each(vectors.matches)('list $list allows $url: $allowed', (vector) => {
    expect(hostListAllows(vector.list, vector.url)).toBe(vector.allowed);
  });
});

describe('the list a person types', () => {
  it('splits on commas, spaces and lines', () => {
    expect(splitHostText('a.example.com, b.example.com\n*.example.org;c.example.com')).toEqual([
      'a.example.com',
      'b.example.com',
      '*.example.org',
      'c.example.com',
    ]);
    expect(splitHostText('  ')).toEqual([]);
  });

  it('names the first entry the server would refuse', () => {
    expect(hostListProblem(['a.example.com', 'https://b.example.com'])).toEqual({
      problem: 'entry',
      entry: 'https://b.example.com',
    });
    expect(hostListProblem(['a.example.com'])).toBeNull();
    expect(hostListProblem(Array.from({ length: 33 }, (_, i) => `h${i}.example.com`))).toEqual({ problem: 'count' });
  });

  it('writes the list as the server stores it', () => {
    expect(normalizeHostList(['API.example.com.', 'api.example.com', '*.Example.org'])).toEqual([
      'api.example.com',
      '*.example.org',
    ]);
  });
});
