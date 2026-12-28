/**
 * The chain-break runbook (ADR-0058 E4.15b, issue 2665). The
 * EliteaSecurityChainBroken alert and the audit trail page link to
 * /deployment/operations#chain-break, so the heading that makes that anchor
 * must exist, and the entry must keep the five parts an operator needs:
 * what the alert means, how to read the state, corruption or tampering, how
 * to re-anchor and what the receiver sees.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const OPERATIONS = fileURLToPath(new URL('../src/content/docs/deployment/operations.mdx', import.meta.url));
const AUDIT_TRAIL = fileURLToPath(new URL('../src/content/docs/console/audit-trail.mdx', import.meta.url));

// slug is the anchor Starlight derives from a heading.
const slug = (heading) =>
  heading
    .toLowerCase()
    .replace(/[^a-z0-9 -]/g, '')
    .trim()
    .replace(/ +/g, '-');

// section is the text from the heading whose anchor is id to the next
// heading of the same or a higher level; null when no heading has it.
function section(text, id) {
  const lines = text.split('\n');
  const start = lines.findIndex((l) => /^#{2,3} /.test(l) && slug(l.replace(/^#+ /, '')) === id);
  if (start < 0) return null;
  const level = lines[start].match(/^#+/)[0].length;
  const end = lines.findIndex((l, i) => i > start && new RegExp(`^#{1,${level}} `).test(l));
  return lines.slice(start, end < 0 ? undefined : end).join('\n');
}

describe('the chain-break runbook', () => {
  const runbook = section(readFileSync(OPERATIONS, 'utf8'), 'chain-break');

  it('has the #chain-break anchor', () => {
    assert.notEqual(runbook, null, 'deployment/operations.mdx has no heading with the anchor #chain-break');
  });

  for (const [part, pattern] of [
    ['what the alert means', /EliteaSecurityChainBroken/],
    ['how to read the state', /GET \/api\/v2\/console\/audit_export\/chain_state/],
    ['corruption or tampering', /[Cc]orruption or tampering/],
    ['how to re-anchor', /POST \/api\/v2\/console\/audit_export\/chain_reanchor/],
    ['what the receiver sees', /chain\.link/],
  ]) {
    it(`says ${part}`, () => {
      assert.match(runbook ?? '', pattern);
    });
  }

  it('fails when the anchor is missing', () => {
    assert.equal(section('## Chain breaks\n\ntext\n', 'chain-break'), null);
    assert.notEqual(section('## Chain break\n\ntext\n', 'chain-break'), null);
  });
});

describe('the tamper-evidence statement', () => {
  const statement = section(readFileSync(AUDIT_TRAIL, 'utf8'), 'tamper-evidence-needs-an-external-receiver');

  it('says an external checkpoint receiver is needed against a database writer', () => {
    assert.notEqual(statement, null, 'console/audit-trail.mdx has no #tamper-evidence-needs-an-external-receiver section');
    assert.match(statement, /external sink that receives the signed checkpoints/);
    assert.match(statement, /outside the database/);
  });

  it('says when a receiver can recompute the chain', () => {
    assert.match(statement ?? '', /`elitea` format, in `identified` mode, with no filter/);
  });
});
