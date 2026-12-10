import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

import { TELEMETRY_BOUNDS, scrubReport, scrubText, utf8Length, type TelemetryReportInput } from './index';

interface ScrubCase {
  readonly name: string;
  readonly input: TelemetryReportInput;
  readonly expected: unknown;
}

const cases = (JSON.parse(readFileSync(new URL('../../test/scrub-cases.json', import.meta.url), 'utf8')) as { cases: ScrubCase[] }).cases;

describe('scrubReport: the shared case file', () => {
  it('has cases', () => {
    assert.ok(cases.length >= 10);
  });
  for (const testCase of cases) {
    it(testCase.name, () => {
      assert.deepStrictEqual(scrubReport(testCase.input), testCase.expected);
    });
  }
  it('is idempotent on every case', () => {
    for (const testCase of cases) {
      const once = scrubReport(testCase.input);
      assert.deepStrictEqual(scrubReport(once), once, testCase.name);
    }
  });
});

describe('scrubReport: no sensitive value survives', () => {
  it('leaves no home user name, query value or credential of the case inputs', () => {
    for (const testCase of cases) {
      const out = JSON.stringify(scrubReport(testCase.input));
      for (const leaked of ['alice', 'bob', 'carol', 'dave', 'abc123', 'hunter2', 'sk-live-1', 'Hunter2pw', 'user:secret', 'eyJhbGci', 'my private plan', 'user typed hello', 's3cr3t']) {
        assert.ok(!out.includes(leaked), `${testCase.name}: ${leaked}`);
      }
    }
  });
});

describe('scrubReport: the bounds', () => {
  const clean = { error_class: 'Error', app_version: '1.4.0', platform: 'web' };

  it('cuts the message at 1 KiB and the stack at 8 KiB, never inside a character', () => {
    const out = scrubReport({ ...clean, message: 'é'.repeat(600), stack: 'at a\n'.repeat(3000) });
    assert.equal(utf8Length(out.message), TELEMETRY_BOUNDS.message);
    assert.equal(out.message, 'é'.repeat(512));
    assert.ok(out.stack !== undefined && utf8Length(out.stack) === TELEMETRY_BOUNDS.stack);
    const odd = scrubReport({ ...clean, message: `a${'€'.repeat(400)}` });
    assert.equal(odd.message, `a${'€'.repeat(341)}`);
  });

  it('keeps the newest 20 allowlisted breadcrumbs', () => {
    const crumbs = Array.from({ length: 25 }, (_, index) => ({ type: 'request', status: 200 + index }));
    const out = scrubReport({ ...clean, message: 'x', breadcrumbs: crumbs });
    assert.equal(out.breadcrumbs?.length, TELEMETRY_BOUNDS.breadcrumbs);
    assert.equal(out.breadcrumbs?.[0]?.status, 205);
    assert.equal(out.breadcrumbs?.[19]?.status, 224);
  });

  it('keeps the whole body under 16 KiB, dropping the oldest breadcrumbs first', () => {
    const route = `/${'r'.repeat(300)}`;
    const crumbs = Array.from({ length: 20 }, () => ({ type: 'navigation', route }));
    const out = scrubReport({ ...clean, message: '"'.repeat(1024), stack: '"'.repeat(8192), breadcrumbs: crumbs });
    assert.ok(utf8Length(JSON.stringify(out)) <= TELEMETRY_BOUNDS.body);
    assert.ok((out.breadcrumbs?.length ?? 0) < 20);
  });

  it('returns a clean report unchanged except for the bounds', () => {
    const report = {
      ...clean,
      message: 'Maximum call stack size exceeded',
      stack: 'RangeError: Maximum call stack size exceeded\n    at walk (https://app.example.com/assets/tree.js:4:11)',
      route: '/agents/:agentId',
      breadcrumbs: [{ type: 'navigation', route: '/agents' }],
    };
    assert.deepStrictEqual(scrubReport(report), report);
    const long = scrubReport({ ...report, message: 'm'.repeat(2000) });
    assert.deepStrictEqual(long, { ...report, message: 'm'.repeat(1024) });
  });
});

describe('scrubText', () => {
  it('reduces every home spelling to ~', () => {
    assert.equal(scrubText('/Users/alice/x'), '~/x');
    assert.equal(scrubText('/home/alice/x'), '~/x');
    assert.equal(scrubText('C:\\Users\\alice\\x'), '~\\x');
    assert.equal(scrubText('file:///C:/Users/alice/x.js'), 'file:///~/x.js');
    assert.equal(scrubText('at fn (/Users/alice/app.js:1:2)'), 'at fn (~/app.js:1:2)');
  });

  it('replaces the user and password of an address', () => {
    assert.equal(scrubText('postgres://app:pw@db:5432/x'), 'postgres://[redacted]@db:5432/x');
    assert.equal(scrubText('https://token@host/p'), 'https://[redacted]@host/p');
    assert.equal(scrubText('fn@https://host/a.js:1:2'), 'fn@https://host/a.js:1:2');
  });

  it('keeps a /home or /Users path inside a web address', () => {
    assert.equal(scrubText('https://h.example.com/home/a.js:1:2'), 'https://h.example.com/home/a.js:1:2');
    assert.equal(scrubText('https://h.example.com/Users/list'), 'https://h.example.com/Users/list');
    assert.equal(scrubText('fn@/home/alice/a.js'), 'fn@~/a.js');
    assert.equal(scrubText('"/Users/alice/a"'), '"~/a"');
  });

  it('removes a v2 personal access token with its prefix and id', () => {
    assert.equal(scrubText('elitea_pat_42_-q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2'), '[token]');
    assert.equal(scrubText('x elitea_pat_7_Ab3 y'), 'x [token] y');
  });

  it('keeps a frame position after a removed query', () => {
    assert.equal(scrubText('https://h/a.js?v=1#x:3:4'), 'https://h/a.js:3:4');
    assert.equal(scrubText('https://h/a?code=1'), 'https://h/a');
  });

  it('keeps ordinary words, short ids and versions', () => {
    for (const text of ['Failed to fetch', 'index-3f2a9c4e.js', 'tokio-1.47.1', 'HTTP 503', 'getDerivedStateFromPropsWithAVeryLongName']) {
      assert.equal(scrubText(text), text);
    }
  });
});
