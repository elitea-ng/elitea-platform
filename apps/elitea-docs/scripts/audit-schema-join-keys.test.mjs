/**
 * The audit event schema reference states what the pseudonymous identity
 * mode does not protect (ADR-0058 §7, issue 2634): the join keys that stay
 * the same on every sink, and that a pseudonymous `security_audit`,
 * `admin_audit` or `run_step` event cannot be hash-reverified by the
 * receiver. A reader who decides to send events to a third party relies on
 * both, so the page must keep them.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const PAGE = fileURLToPath(new URL('../src/content/docs/reference/audit-event-schema.mdx', import.meta.url));
const page = readFileSync(PAGE, 'utf8');

const section = (() => {
  const start = page.indexOf('## Pseudonymous identity mode');
  assert.ok(start >= 0, 'the page has no "Pseudonymous identity mode" section');
  const end = page.indexOf('\n## ', start + 1);
  return page.slice(start, end < 0 ? undefined : end);
})();

const JOIN_KEYS = [
  '`event_id`',
  '`chain.hash`',
  '`correlation_id`',
  '`conversation_id`',
  '`trace_id`',
  '`span_id`',
  '`parent_span_id`',
  '`signal.folded`',
];

describe('audit event schema: pseudonymous mode limits', () => {
  it('lists the join keys that are not replaced', () => {
    const paragraph = section.split('\n').find((line) => line.startsWith('**Join keys are not replaced.**'));
    assert.ok(paragraph, 'the "Join keys are not replaced." paragraph is missing');
    for (const key of JOIN_KEYS) {
      assert.ok(paragraph.includes(key), `the join key list lacks ${key}`);
    }
    assert.match(paragraph, /folded ids/);
  });

  it('says a pseudonymous security_audit, admin_audit or run_step event cannot be hash-reverified', () => {
    assert.match(
      section,
      /A pseudonymous `security_audit`, `admin_audit` or `run_step` event cannot be hash-reverified by the receiver/,
    );
  });
});
