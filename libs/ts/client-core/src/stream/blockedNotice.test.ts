import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  BLOCKED_NOTICE_HEADLINES,
  BLOCKED_NOTICE_KINDS,
  BLOCKED_NOTICE_LINES,
  MAX_BLOCKED_NOTICES,
  blockedNoticeKey,
  blockedNoticeOf,
  blockedNoticesOf,
  blockedNoticeText,
  fillBlockedNoticeMessage,
  gatewayRefusalNotice,
  parseBlockedNotice,
  parseBlockedNotices,
  type BlockedNotice,
} from './blockedNotice';
import { delegationNoticeOf } from './delegationNotice';
import { TOOL_CALL_TYPES, TURN_FAILURE_TYPES, parseEventData } from './frameTypes';

// The contract's examples are the fixtures: read v2.yaml with the YAML reader
// the web app's spec gates use (apps/elitea-web/scripts/check-spec-examples.mjs).
const SPEC = fileURLToPath(new URL('../../../../../services/elitea-main/api/openapi/v2.yaml', import.meta.url));
const WEB_PACKAGE = fileURLToPath(new URL('../../../../../apps/elitea-web/package.json', import.meta.url));

interface Example {
  readonly summary?: string;
  readonly value: Record<string, unknown>;
}

interface Spec {
  readonly components: {
    readonly examples: Record<string, Example>;
    readonly schemas: Record<string, { readonly example?: Record<string, unknown>; readonly properties: Record<string, { enum?: string[] }> }>;
  };
}

function loadSpec(): Spec {
  const yaml = createRequire(WEB_PACKAGE)('js-yaml') as { load(text: string, options: { schema: unknown }): unknown; CORE_SCHEMA: unknown };
  return yaml.load(readFileSync(SPEC, 'utf8'), { schema: yaml.CORE_SCHEMA }) as Spec;
}

const spec = loadSpec();
const examples = Object.entries(spec.components.examples).filter(([name]) => name.startsWith('BlockedNotice'));

/** The typed notice an example should parse to: the wire value, renamed. */
function expected(value: Record<string, unknown>): BlockedNotice {
  const { retry_after: retryAfter, ...rest } = value;
  return { ...rest, ...(retryAfter === undefined ? {} : { retryAfter }) } as unknown as BlockedNotice;
}

describe('the contract examples', () => {
  it('the kinds are the schema enum', () => {
    assert.deepEqual([...BLOCKED_NOTICE_KINDS], spec.components.schemas.BlockedNotice?.properties.kind?.enum);
  });

  it('every kind and guardrail stage has an example', () => {
    const covered = new Set(examples.map(([, e]) => blockedNoticeKey(parseBlockedNotice(e.value) as BlockedNotice)));
    for (const kind of BLOCKED_NOTICE_KINDS) {
      if (kind === 'guardrail') {
        assert.ok(covered.has('blockedNotice.guardrail.input'), 'guardrail input');
        assert.ok(covered.has('blockedNotice.guardrail.output'), 'guardrail output');
      } else {
        assert.ok(covered.has(`blockedNotice.${kind}`), kind);
      }
    }
  });

  for (const [name, example] of examples) {
    it(`${name} parses to its typed notice`, () => {
      assert.deepEqual(parseBlockedNotice(example.value), expected(example.value));
    });
  }

  it('the schema example parses', () => {
    const example = spec.components.schemas.BlockedNotice?.example;
    assert.ok(example);
    assert.deepEqual(parseBlockedNotice(example), expected(example));
  });
});

describe('parseBlockedNotice', () => {
  const base = { kind: 'rate_limited', reference: '0123456789abcdef0123456789abcdef', retry_after: 30, reported: true };

  const rejected: [string, unknown][] = [
    ['an unknown kind', { ...base, kind: 'quarantined' }],
    ['no kind', { reported: true }],
    ['a kind that is not a string', { ...base, kind: 3 }],
    ['an array', [base]],
    ['null', null],
    ['a string', 'guardrail'],
    ['a number', 7],
    ['undefined', undefined],
  ];
  for (const [name, value] of rejected) {
    it(`${name} gives undefined, never a throw`, () => {
      assert.equal(parseBlockedNotice(value), undefined);
    });
  }

  const dropped: [string, Record<string, unknown>, keyof BlockedNotice][] = [
    ['a reference of 31 characters', { ...base, reference: '0123456789abcdef0123456789abcde' }, 'reference'],
    ['an upper-case reference', { ...base, reference: '0123456789ABCDEF0123456789ABCDEF' }, 'reference'],
    ['a uuid reference (the event id form)', { ...base, reference: '01234567-89ab-cdef-0123-456789abcdef' }, 'reference'],
    ['a reference that is not a string', { ...base, reference: 12 }, 'reference'],
    ['a negative retry_after', { ...base, retry_after: -5 }, 'retryAfter'],
    ['a zero retry_after', { ...base, retry_after: 0 }, 'retryAfter'],
    ['a fractional retry_after', { ...base, retry_after: 1.5 }, 'retryAfter'],
    ['a retry_after above int32', { ...base, retry_after: 2 ** 31 }, 'retryAfter'],
    ['a retry_after string', { ...base, retry_after: '30' }, 'retryAfter'],
    ['an over-long policy', { ...base, policy: 'x'.repeat(121) }, 'policy'],
    ['a blank policy', { ...base, policy: '   ' }, 'policy'],
    ['a stage on another kind', { ...base, stage: 'input' }, 'stage'],
    ['a retry_after on a kind that is not a throttle', { ...base, kind: 'suspended' }, 'retryAfter'],
    ['a retry_after on a budget refusal', { ...base, kind: 'budget_exceeded' }, 'retryAfter'],
    ['an unknown stage', { ...base, kind: 'guardrail', stage: 'tool' }, 'stage'],
  ];
  for (const [name, value, field] of dropped) {
    it(`${name} is dropped, never the notice`, () => {
      const notice = parseBlockedNotice(value);
      assert.ok(notice !== undefined);
      assert.equal(field in notice, false);
      assert.equal(notice.kind, value.kind);
    });
  }

  it('trims the policy and keeps one of 120 characters', () => {
    assert.equal(parseBlockedNotice({ ...base, policy: '  Team budget  ' })?.policy, 'Team budget');
    assert.equal(parseBlockedNotice({ ...base, policy: 'é'.repeat(120) })?.policy, 'é'.repeat(120));
  });

  it('reads reported as true only when it is true', () => {
    assert.equal(parseBlockedNotice({ kind: 'suspended' })?.reported, false);
    assert.equal(parseBlockedNotice({ kind: 'suspended', reported: 'yes' })?.reported, false);
    assert.equal(parseBlockedNotice({ kind: 'suspended', reported: true })?.reported, true);
  });

  it('ignores fields it does not know', () => {
    assert.deepEqual(parseBlockedNotice({ kind: 'cap_reached', reported: false, detector: 'x', labels: ['y'], score: 0.9 }), {
      kind: 'cap_reached',
      reported: false,
    });
  });
});

describe('the readers', () => {
  const notice = { kind: 'egress_refused', reference: 'a3b4c5d6e7f8091a2b3c4d5e6f708192', reported: true };

  it('blockedNoticeOf reads a frame member', () => {
    assert.equal(blockedNoticeOf({ blocked_notice: notice })?.kind, 'egress_refused');
    assert.equal(blockedNoticeOf({}), undefined);
    assert.equal(blockedNoticeOf(null), undefined);
    assert.equal(blockedNoticeOf({ blocked_notice: { kind: 'unknown' } }), undefined);
  });

  it('blockedNoticesOf reads at most 16 notices and drops what is not one', () => {
    const many = Array.from({ length: 20 }, () => notice);
    assert.equal(blockedNoticesOf({ blocked_notices: many }).length, MAX_BLOCKED_NOTICES);
    assert.deepEqual(parseBlockedNotices([notice, { kind: 'nope' }, 3, null]).map((n) => n.kind), ['egress_refused']);
    assert.deepEqual(blockedNoticesOf({ notices: [] }), []);
    assert.deepEqual(parseBlockedNotices('not an array'), []);
  });
});

describe('an old client ignores the object', () => {
  const notice = { kind: 'guardrail', stage: 'output', reference: '9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e', reported: false };

  function without(frame: Record<string, unknown>, path: readonly string[]): Record<string, unknown> {
    const copy = structuredClone(frame);
    let at: Record<string, unknown> = copy;
    for (const key of path.slice(0, -1)) at = at[key] as Record<string, unknown>;
    delete at[path[path.length - 1] as string];
    return copy;
  }

  const cases: [string, Record<string, unknown>, readonly string[]][] = [
    ['a failure frame', { type: 'llm_error', content: 'The model refused the request.', response_metadata: { blocked_notice: notice } }, ['response_metadata', 'blocked_notice']],
    ['an agent_exception frame', { type: 'agent_exception', content: 'safe failure', response_metadata: { blocked_notice: notice } }, ['response_metadata', 'blocked_notice']],
    [
      'a tool error frame',
      {
        type: 'agent_tool_error',
        content: 'refused',
        response_metadata: { tool_name: 'fetch', tool_run_id: 'call-1', finish_reason: 'error', error: 'refused', blocked_notice: { kind: 'tool_denied', reported: true } },
      },
      ['response_metadata', 'blocked_notice'],
    ],
    ['a notices response', { run_id: 'run-1', notices: [], blocked_notices: [notice] }, ['blocked_notices']],
  ];

  for (const [name, frame, path] of cases) {
    it(`${name} reads the same with and without the member`, () => {
      const withMember = parseEventData(JSON.stringify(frame));
      const plain = parseEventData(JSON.stringify(without(frame, path)));
      assert.ok(withMember !== undefined && plain !== undefined);
      // What the existing readers derive is identical.
      const type = String(withMember.type);
      assert.equal(TURN_FAILURE_TYPES.has(type), TURN_FAILURE_TYPES.has(String(plain.type)));
      assert.equal(TOOL_CALL_TYPES.has(type), TOOL_CALL_TYPES.has(String(plain.type)));
      assert.deepEqual(withMember.content, plain.content);
      assert.deepEqual(withMember.notices, plain.notices);
      assert.deepEqual(delegationNoticeOf(withMember.response_metadata), delegationNoticeOf(plain.response_metadata));
      // The parsed frame is the frame without the member, plus the member.
      assert.deepEqual(without(withMember as Record<string, unknown>, path), plain);
    });
  }
});

describe('blockedNoticeText', () => {
  const every: BlockedNotice[] = BLOCKED_NOTICE_KINDS.flatMap((kind): BlockedNotice[] => {
    const full = { policy: 'Customer data', reference: '0123456789abcdef0123456789abcdef', retryAfter: 30, reported: true };
    return kind === 'guardrail'
      ? [{ kind, reported: false }, { kind, stage: 'input', ...full }, { kind, stage: 'output', ...full }]
      : [{ kind, reported: false }, { kind, ...full }];
  });

  it('names the kind and the stage in a stable key', () => {
    assert.equal(blockedNoticeText({ kind: 'guardrail', stage: 'input', reported: false })[0]?.key, 'blockedNotice.guardrail.input');
    assert.equal(blockedNoticeText({ kind: 'guardrail', stage: 'output', reported: false })[0]?.key, 'blockedNotice.guardrail.output');
    assert.equal(blockedNoticeText({ kind: 'budget_exceeded', reported: false })[0]?.key, 'blockedNotice.budget_exceeded');
    for (const notice of every) {
      const [headline] = blockedNoticeText(notice);
      assert.ok(headline !== undefined && headline.source !== '', blockedNoticeKey(notice));
      assert.equal(headline.source, BLOCKED_NOTICE_HEADLINES[headline.key]);
    }
  });

  it('adds the policy, the wait, reported and the reference, in that order, only when present', () => {
    const lines = blockedNoticeText({ kind: 'rate_limited', policy: 'Team limit', retryAfter: 45, reference: 'ffffffffffffffffffffffffffffffff', reported: true });
    assert.deepEqual(
      lines.map((line) => line.key),
      ['blockedNotice.rate_limited', 'blockedNotice.policy', 'blockedNotice.retry', 'blockedNotice.reported', 'blockedNotice.reference'],
    );
    assert.deepEqual(lines.map((line) => fillBlockedNoticeMessage(line)), [
      'Too many requests right now.',
      'Control: Team limit',
      'Try again in 45 seconds.',
      'Refusals are reported to your administrators.',
      'Reference for your administrator: ffffffffffffffffffffffffffffffff',
    ]);
    assert.deepEqual(blockedNoticeText({ kind: 'access_denied', reported: false }).map((line) => line.key), ['blockedNotice.access_denied']);
  });

  it('words a wait of one second in the singular', () => {
    const lines = blockedNoticeText({ kind: 'rate_limited', retryAfter: 1, reported: false });
    assert.deepEqual(lines.map((line) => line.key), ['blockedNotice.rate_limited', 'blockedNotice.retryOne']);
    assert.equal(fillBlockedNoticeMessage(lines[1]!), 'Try again in 1 second.');
  });

  it('fills a translation with the same placeholders', () => {
    const [, policy] = blockedNoticeText({ kind: 'suspended', policy: 'Breaker', reported: false });
    assert.ok(policy);
    assert.equal(fillBlockedNoticeMessage(policy, 'Contrôle : <policy>'), 'Contrôle : Breaker');
  });

  it('no text names a detector, a label or a score, and placeholders are only policy, retry and reference', () => {
    const sources = [...Object.values(BLOCKED_NOTICE_HEADLINES), ...Object.values(BLOCKED_NOTICE_LINES).map((line) => line.source)];
    for (const notice of every) for (const line of blockedNoticeText(notice)) sources.push(line.source);
    const forbidden = /detector|label|score|confidence|classifier|regex|pattern|heuristic|injection|jailbreak|secret|pii|personal data|threshold|<(?!policy>|retry>|reference>)[a-z_]+>/i;
    for (const source of sources) {
      assert.doesNotMatch(source, forbidden, source);
    }
  });
});

describe('gatewayRefusalNotice (a desktop local turn, ADR-0058 E6.5)', () => {
  const reference = '3f2a9c4e8b1d6a7f0e5c2b9d4a8f1e6c';

  it("maps exactly the codes of the caller contract's notice_kinds table, to its kinds", () => {
    const contractPath = fileURLToPath(new URL('../../../../../conformance/llm-caller/contract.json', import.meta.url));
    const contract = JSON.parse(readFileSync(contractPath, 'utf8')) as {
      notice_kinds: { codes: Record<string, string> };
      refusals: { code: string }[];
    };
    const table = contract.notice_kinds.codes;
    assert.ok(Object.keys(table).length > 0);
    for (const [code, kind] of Object.entries(table)) assert.equal(gatewayRefusalNotice({ code })?.kind, kind, code);
    for (const { code } of contract.refusals) assert.equal(gatewayRefusalNotice({ code }) !== undefined, Object.hasOwn(table, code), code);
  });

  it('maps each gateway refusal code to its kind', () => {
    const kind = (code: string) => gatewayRefusalNotice({ code })?.kind;
    assert.equal(kind('model_gateway.guardrail_blocked'), 'guardrail');
    assert.equal(kind('model_gateway.rate_limited'), 'rate_limited');
    assert.equal(kind('model_gateway.member_budget_exhausted'), 'budget_exceeded');
    assert.equal(kind('model_gateway.project_budget_exhausted'), 'budget_exceeded');
    assert.equal(kind('model_gateway.budget_exhausted'), 'budget_exceeded');
    assert.equal(kind('model_gateway.forbidden'), 'access_denied');
    for (const code of ['model_gateway.unavailable', 'model_gateway.rejected', 'model_gateway.provider_quota_refused', 'MODEL_RATE_LIMITED', 'toString', '__proto__', '']) {
      assert.equal(gatewayRefusalNotice({ code }), undefined, code);
    }
  });

  it('keeps the stage, reference and wait that fit, and never a control name', () => {
    assert.deepEqual(gatewayRefusalNotice({ code: 'model_gateway.guardrail_blocked', stage: 'input', reference }), { kind: 'guardrail', stage: 'input', reference, reported: false });
    assert.deepEqual(gatewayRefusalNotice({ code: 'model_gateway.rate_limited', retry_after: 30, reference }), { kind: 'rate_limited', retryAfter: 30, reference, reported: false });
    // An older gateway: the code alone.
    assert.deepEqual(gatewayRefusalNotice({ code: 'model_gateway.guardrail_blocked' }), { kind: 'guardrail', reported: false });
    // Values that do not fit are dropped, not the notice.
    assert.deepEqual(gatewayRefusalNotice({ code: 'model_gateway.guardrail_blocked', stage: 'input'.repeat(500), reference: 'NOT-A-REFERENCE' }), { kind: 'guardrail', reported: false });
    assert.deepEqual(gatewayRefusalNotice({ code: 'model_gateway.forbidden', stage: 'input', retry_after: 5 }), { kind: 'access_denied', reported: false });
  });
});
