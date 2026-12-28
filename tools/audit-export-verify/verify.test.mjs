// Tests of the receiver-side export verifier (ADR-0058 E4.8b, issue 2663).
import { strict as assert } from 'node:assert';
import { createPrivateKey, sign } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import { check, checkpointBytes, linkBytes, loadKeys, parseEvents, verifyCheckpoint, verifyLink } from './verify.mjs';

const fixturePath = fileURLToPath(
  new URL('../../libs/jsonschema/audit/v2/fixtures/chain_checkpoint_signature.golden.json', import.meta.url),
);
const golden = JSON.parse(readFileSync(fixturePath, 'utf8'));
const linkGolden = JSON.parse(
  readFileSync(fileURLToPath(new URL('../../libs/jsonschema/audit/v2/fixtures/chain_link_signature.golden.json', import.meta.url)), 'utf8'),
);
const keys = loadKeys(JSON.stringify(golden.public_keys));
const priv = createPrivateKey({
  key: Buffer.concat([Buffer.from('302e020100300506032b657004220420', 'hex'), Buffer.from(golden.seed_hex, 'hex')]),
  format: 'der',
  type: 'pkcs8',
});

function checkpoint(fields) {
  const e = structuredClone(golden.event);
  Object.assign(e, fields.envelope ?? {});
  e.details = { ...e.details, ...(fields.details ?? {}), signature: '' };
  for (const [k, v] of Object.entries(e.details)) if (v === undefined) delete e.details[k];
  e.details.signature = sign(null, checkpointBytes(e), priv).toString('base64');
  return e;
}

function audit(seq, chainSeq) {
  return {
    source: 'admin_audit',
    event_type: 'api',
    delivery_seq: seq,
    chain: { partition: '0', sequence: chainSeq, prev_hash: `h${chainSeq - 1}`, hash: `h${chainSeq}` },
  };
}

describe('the golden vector', () => {
  it('gives the canonical bytes the Go producer signs', () => {
    assert.equal(checkpointBytes(golden.event).toString('hex'), golden.canonical_hex);
  });
  it('verifies under the published key', () => {
    assert.equal(verifyCheckpoint(keys, golden.event), null);
  });
  it('fails when any signed field changes', () => {
    for (const change of [
      (e) => (e.details.delivery_seq_high = 1041),
      (e) => (e.details.head_hash = '4'.repeat(64)),
      (e) => delete e.details.chain_status,
      (e) => (e.delivery_seq = 1044),
      (e) => (e.time = '2026-12-07T11:00:00Z'),
      (e) => (e.source = 'run_step'),
    ]) {
      const e = structuredClone(golden.event);
      change(e);
      assert.equal(verifyCheckpoint(keys, e), 'signature does not verify');
    }
  });
  it('names an unknown key', () => {
    const e = structuredClone(golden.event);
    e.details.key_id = 'someone-else';
    assert.match(verifyCheckpoint(keys, e), /unknown key_id/);
  });
});

describe('check', () => {
  it('passes a complete delivery with its checkpoint', () => {
    const events = [audit(1, 1), audit(2, 2), checkpoint({ envelope: { delivery_seq: 3 }, details: { delivery_seq_high: 2, length: 2 } })];
    const { findings } = check(events, keys, { chainLinks: true });
    assert.deepEqual(findings, []);
  });
  it('finds a withheld range', () => {
    const events = [audit(1, 1), audit(4, 4), checkpoint({ envelope: { delivery_seq: 5 }, details: { delivery_seq_high: 4 } })];
    const { findings } = check(events, keys);
    assert.deepEqual(findings.map((f) => [f.kind, f.from, f.to]), [['withheld_range', 2, 3]]);
  });
  it('finds a truncated tail the checkpoint vouches for', () => {
    // Event 3 is the partition's last delivery the checkpoint vouches for;
    // the receiver holds only event 1.
    const events = [audit(1, 1), checkpoint({ envelope: { delivery_seq: 2 }, details: { delivery_seq_high: 3 } })];
    const { findings } = check(events, keys);
    assert.ok(findings.some((f) => f.kind === 'truncated_tail'), JSON.stringify(findings));
  });
  it('finds a forged checkpoint', () => {
    const forged = checkpoint({ envelope: { delivery_seq: 3 }, details: { delivery_seq_high: 2 } });
    forged.details.delivery_seq_high = 1;
    const { findings } = check([audit(1, 1), audit(2, 2), forged], keys);
    assert.deepEqual(findings.map((f) => f.kind), ['bad_checkpoint']);
  });
  it('finds a link break on an unfiltered sink only', () => {
    const broken = audit(2, 2);
    broken.chain.prev_hash = 'other';
    assert.deepEqual(check([audit(1, 1), broken], keys).findings, []);
    assert.deepEqual(check([audit(1, 1), broken], keys, { chainLinks: true }).findings.map((f) => f.kind), ['link_break']);
  });
  it('notes a security_audit checkpoint from a producer without delivery_seq', () => {
    const e = checkpoint({ envelope: { source: 'security_audit', delivery_seq: undefined }, details: { delivery_seq_high: undefined, partition: '3' } });
    delete e.delivery_seq;
    e.details.signature = sign(null, checkpointBytes(e), priv).toString('base64');
    const { findings, notes } = check([e], keys);
    assert.deepEqual(findings, []);
    assert.ok(notes.some((n) => n.includes('sequence unavailable for stream security_audit')));
  });
  it('checks a chain named by a GUID next to the old chain of the same source (schema 2)', () => {
    const nil = '00000000-0000-0000-0000-000000000000';
    const part = (seq, partition, chainSeq) => ({
      source: 'admin_audit',
      event_type: 'api',
      delivery_seq: seq,
      chain: { partition, sequence: chainSeq, prev_hash: `${partition}:h${chainSeq - 1}`, hash: `${partition}:h${chainSeq}` },
    });
    const cp = (seq, partition, high) =>
      checkpoint({ envelope: { delivery_seq: seq }, details: { partition, delivery_seq_high: high } });
    // The old chain ends and the chain of the GUID partition starts after it.
    const ok = [part(1, '0', 1), part(2, '0', 2), part(3, nil, 1), part(4, nil, 2), cp(5, '0', 2), cp(6, nil, 4)];
    assert.deepEqual(check(ok, keys, { chainLinks: true }).findings, []);
    const cut = [part(1, '0', 1), part(2, '0', 2), part(3, nil, 1), cp(4, nil, 5)];
    assert.ok(check(cut, keys).findings.some((f) => f.kind === 'truncated_tail'));
    const broken = [part(1, nil, 1), { ...part(2, nil, 2), chain: { ...part(2, nil, 2).chain, prev_hash: 'x' } }];
    assert.deepEqual(check(broken, keys, { chainLinks: true }).findings.map((f) => f.kind), ['link_break']);
  });
  it('finds a withheld range and a truncated tail on security_audit (issue 3331)', () => {
    const sec = (seq, chainSeq) => ({
      source: 'security_audit',
      event_type: 'ai.elitea.security.v1.decision',
      delivery_seq: seq,
      chain: { partition: '42', sequence: chainSeq, prev_hash: `h${chainSeq - 1}`, hash: `h${chainSeq}` },
    });
    const cp = (seq, high) =>
      checkpoint({ envelope: { source: 'security_audit', delivery_seq: seq }, details: { partition: '42', delivery_seq_high: high, chain_status: undefined } });
    assert.deepEqual(check([sec(1, 1), sec(2, 2), cp(3, 2)], keys).findings, []);
    assert.deepEqual(
      check([sec(1, 1), sec(4, 4), cp(5, 4)], keys).findings.map((f) => f.kind),
      ['withheld_range'],
    );
    assert.ok(check([sec(1, 1), cp(2, 3)], keys).findings.some((f) => f.kind === 'truncated_tail'));
  });
  it('finds a withheld admin_audit range and tail from a project sink\'s headless delivery checkpoint (issue 2387)', () => {
    // A project sink receives its project's admin_audit rows with no chain
    // block (the global chain is not its own) and, for partition "0", a
    // signed delivery checkpoint: delivery_seq_high only, no head_hash, no
    // length, no chain status, its project as tenant.
    const row = (seq) => ({ source: 'admin_audit', event_type: 'api', event_id: `admin_audit:${seq}`, delivery_seq: seq, tenant: { project_id: 9101 } });
    const delivery = (seq, high) => {
      const cp = checkpoint({
        envelope: { source: 'admin_audit', delivery_seq: seq, tenant: { project_id: 9101 } },
        details: { partition: '0', delivery_seq_high: high, head_hash: undefined, length: undefined, chain_status: undefined },
      });
      assert.equal(cp.details.head_hash, undefined);
      assert.equal(verifyCheckpoint(keys, cp), null);
      return cp;
    };
    const intact = [row(1), row(2), row(3), delivery(4, 3)];
    assert.deepEqual(check(intact, keys).findings, []);
    // One row withheld in the middle: the delivery_seq gap names it.
    assert.deepEqual(
      check([row(1), row(3), delivery(4, 3)], keys).findings.map((f) => [f.kind, f.from, f.to]),
      [['withheld_range', 2, 2]],
    );
    // The last row withheld: the checkpoint's delivery_seq follows it, and
    // it vouches for the row.
    const tail = check([row(1), row(2), delivery(4, 3)], keys).findings.map((f) => f.kind);
    assert.deepEqual(tail, ['withheld_range', 'truncated_tail']);
    // The script's exit codes over the same files.
    const dir = mkdtempSync(join(tmpdir(), 'verify-project-'));
    const keyFile = join(dir, 'keys.json');
    writeFileSync(keyFile, JSON.stringify(golden.public_keys));
    const script = fileURLToPath(new URL('./verify.mjs', import.meta.url));
    const write = (name, events) => {
      const file = join(dir, name);
      writeFileSync(file, events.map((e) => JSON.stringify(e)).join('\n') + '\n');
      return file;
    };
    const ok = spawnSync(process.execPath, [script, '--keys', keyFile, write('intact.ndjson', intact)]);
    assert.equal(ok.status, 0, ok.stdout.toString());
    const withheld = spawnSync(process.execPath, [script, '--keys', keyFile, write('withheld.ndjson', [row(1), row(3), delivery(4, 3)])]);
    assert.equal(withheld.status, 1, withheld.stdout.toString());
    assert.match(withheld.stdout.toString(), /FINDING withheld_range: delivery_seq 2\.\.2 not received/);
  });
  it('notes the final checkpoint of a deleted project (E0.16b)', () => {
    const sig = (seq) => ({ source: 'security_signal', event_type: 'security_signal.x', delivery_seq: seq, chain: { partition: '3', sequence: seq } });
    const final = checkpoint({ envelope: { source: 'security_signal', delivery_seq: 3 }, details: { partition: '3', delivery_seq_high: 2, chain_status: 'deleted' } });
    const { findings, notes } = check([sig(1), sig(2), final], keys);
    assert.deepEqual(findings, []);
    assert.ok(notes.some((n) => n.includes('project was deleted')), JSON.stringify(notes));
  });
  it('finds one delivery_seq on two different events, not a re-send', () => {
    const a = { ...audit(1, 1), event_id: 'a' };
    const resent = { ...audit(1, 1), event_id: 'a' };
    const other = { ...audit(1, 1), event_id: 'b' };
    assert.deepEqual(check([a, resent], keys).findings, []);
    assert.deepEqual(check([a, other], keys).findings.map((f) => f.kind), ['repeated_seq']);
  });
  it('exits 2, not 1, on a file cut mid-line or a bad key file', () => {
    const dir = mkdtempSync(join(tmpdir(), 'verify-'));
    const keyFile = join(dir, 'keys.json');
    writeFileSync(keyFile, JSON.stringify(golden.public_keys));
    const cut = join(dir, 'cut.ndjson');
    writeFileSync(cut, JSON.stringify(golden.event) + '\n{"source":"admin_au');
    const script = fileURLToPath(new URL('./verify.mjs', import.meta.url));
    assert.equal(spawnSync(process.execPath, [script, '--keys', keyFile, cut]).status, 2);
    writeFileSync(keyFile, '{"keys":[{"id":"x","public_key":"not pem"}]}');
    const ok = join(dir, 'ok.ndjson');
    writeFileSync(ok, JSON.stringify(golden.event) + '\n');
    assert.equal(spawnSync(process.execPath, [script, '--keys', keyFile, ok]).status, 2);
  });
  it('reads NDJSON and json_array batches', () => {
    assert.equal(parseEvents('{"a":1}\n{"a":2}\n').length, 2);
    assert.equal(parseEvents('[{"a":1},{"a":2}]').length, 2);
    assert.equal(parseEvents('[{"a":1}]\n[{"a":2},{"a":3}]\n').length, 3);
  });
});

describe('chain links (E4.15a, issue 2571)', () => {
  it('gives the canonical bytes the Go producer signs', () => {
    assert.equal(linkBytes(linkGolden.event).toString('hex'), linkGolden.canonical_hex);
  });
  it('verifies under the published key, whoever is named as the acknowledger', () => {
    assert.equal(verifyLink(keys, linkGolden.event), null);
    const pseudonymous = structuredClone(linkGolden.event);
    pseudonymous.details.acknowledged_by = 'p-1f2e';
    assert.equal(verifyLink(keys, pseudonymous), null);
  });
  it('fails when any signed field changes', () => {
    for (const change of [
      (e) => (e.details.reason += '.'),
      (e) => (e.details.break_sequence += 1),
      (e) => (e.details.acknowledged_at_sequence += 1),
      (e) => (e.details.partition = '4'),
      (e) => (e.time = '2026-12-07T12:00:00Z'),
    ]) {
      const e = structuredClone(linkGolden.event);
      change(e);
      assert.equal(verifyLink(keys, e), 'signature does not verify');
    }
  });
  it('counts a link in the delivery sequence and reports a forged one', () => {
    const link = structuredClone(linkGolden.event);
    link.delivery_seq = 2;
    const sig = (seq) => ({ source: 'security_signal', event_type: 'security_signal.x', delivery_seq: seq, chain: { partition: '3', sequence: seq } });
    const ok = check([sig(1), link, sig(3)], keys);
    assert.deepEqual(ok.findings, []);
    assert.ok(ok.notes.some((n) => n.includes('re-anchored')));
    const forged = structuredClone(link);
    forged.details.acknowledged_at_sequence = 99;
    assert.deepEqual(check([sig(1), forged, sig(3)], keys).findings.map((f) => f.kind), ['bad_link']);
  });
});

describe('acknowledged breaks (E4.15b, issue 2665)', () => {
  // A chain.link of admin_audit partition 0 signed with the test key.
  function link(fields) {
    const e = {
      schema: 'elitea.audit.v1',
      event_id: `link-${fields.break_sequence}`,
      time: '2026-12-07T11:15:00.123456Z',
      source: 'admin_audit',
      event_type: 'chain.link',
      delivery_seq: fields.delivery_seq,
      details: {
        partition: '0',
        break_sequence: fields.break_sequence,
        acknowledged_at_sequence: fields.acknowledged_at_sequence,
        acknowledged_by: '42',
        reason: 'Reviewed the restored audit table.',
        key_id: golden.public_keys.keys[0].id,
        signature: '',
      },
    };
    e.details.signature = sign(null, linkBytes(e), priv).toString('base64');
    return e;
  }
  const chainOf = (n, brokenAt, status) => {
    const out = [];
    for (let i = 1; i <= n; i++) {
      const e = audit(i, i);
      if (i === brokenAt) e.chain.prev_hash = 'other';
      if (status && i >= status.from && i <= status.to) e.chain.status = `broken_since=${status.from}`;
      out.push(e);
    }
    return out;
  };

  it('reports a link break with a valid chain.link as acknowledged and resumes after it', () => {
    const events = [...chainOf(6, 3), link({ delivery_seq: 7, break_sequence: 3, acknowledged_at_sequence: 4 })];
    const { findings, notes, acknowledged } = check(events, keys, { chainLinks: true });
    assert.deepEqual(findings, []);
    assert.deepEqual(acknowledged.map((a) => [a.break_sequence, a.acknowledged_at_sequence]), [[3, 4]]);
    assert.ok(notes.some((n) => n.includes('break at chain sequence 3 acknowledged')), JSON.stringify(notes));
  });
  it('still finds a second break after the acknowledged position', () => {
    const events = chainOf(8, 3);
    events[5].chain.prev_hash = 'other'; // chain sequence 6
    events.push(link({ delivery_seq: 9, break_sequence: 3, acknowledged_at_sequence: 4 }));
    const { findings } = check(events, keys, { chainLinks: true });
    assert.deepEqual(findings.map((f) => f.kind), ['link_break']);
    assert.match(findings[0].message, /sequence 6/);
  });
  // The platform.chain_broken signal of a missing range at sequence 5.
  const gapSignal = (seq) => ({
    source: 'security_signal', event_type: 'security_signal.platform.chain_broken', delivery_seq: 1,
    signal: { type: 'platform.chain_broken', labels: ['reason:row_missing', 'stream:admin_audit', 'partition:0', `sequence:${seq}`] },
  });
  it('acknowledges a missing range at the next received row the platform recorded it at', () => {
    const events = chainOf(6).filter((e) => e.chain.sequence !== 3 && e.chain.sequence !== 4);
    events.forEach((e, i) => (e.delivery_seq = i + 1));
    events.push(link({ delivery_seq: 5, break_sequence: 5, acknowledged_at_sequence: 5 }), gapSignal(5));
    const { findings, acknowledged } = check(events, keys, { chainLinks: true });
    assert.deepEqual(findings, []);
    assert.equal(acknowledged.length, 1);
  });
  it('does not cover a missing range with the link of a later row that did not link', () => {
    const events = chainOf(6).filter((e) => e.chain.sequence !== 3 && e.chain.sequence !== 4);
    events.forEach((e, i) => (e.delivery_seq = i + 1));
    events.push(link({ delivery_seq: 5, break_sequence: 5, acknowledged_at_sequence: 5 }));
    const { findings, acknowledged } = check(events, keys, { chainLinks: true });
    assert.deepEqual(findings.map((f) => f.kind), ['link_break']);
    assert.match(findings[0].message, /3\.\.4 not received/);
    assert.deepEqual(acknowledged, []);
  });
  it('matches a ledger link on its epoch, not on the sequence alone', () => {
    const ledgerLink = (epoch, seq) => {
      const e = {
        schema: 'elitea.audit.v1', event_id: `ledger-link-${epoch}-${seq}`, time: '2026-12-07T11:15:00.123456Z',
        source: 'security_signal', event_type: 'chain.link', delivery_seq: 10,
        details: { partition: '3', epoch, break_sequence: seq, acknowledged_epoch: epoch, acknowledged_at_sequence: seq,
          acknowledged_by: '42', reason: 'Reviewed.', key_id: golden.public_keys.keys[0].id, signature: '' },
      };
      e.details.signature = sign(null, linkBytes(e), priv).toString('base64');
      return e;
    };
    const statusAt = (epoch) => ({
      source: 'security_signal', event_type: 'chain.checkpoint', delivery_seq: 11,
      details: { partition: '3', epoch, chain_status: 'broken_since=5', key_id: 'x', signature: '' },
    });
    const other = check([ledgerLink(3, 5), statusAt(1)], keys);
    assert.deepEqual(other.acknowledged, []);
    assert.ok(other.notes.some((n) => n.includes('not acknowledged')), JSON.stringify(other.notes));
    const same = check([ledgerLink(3, 5), statusAt(3)], keys);
    assert.equal(same.acknowledged.length, 1);
  });
  it('reports a broken_since status with a valid link as acknowledged, without one as not', () => {
    const marked = chainOf(4, undefined, { from: 2, to: 3 });
    const withLink = check([...marked, link({ delivery_seq: 5, break_sequence: 2, acknowledged_at_sequence: 3 })], keys);
    assert.deepEqual(withLink.findings, []);
    assert.equal(withLink.acknowledged.length, 1);
    const without = check(marked, keys);
    assert.deepEqual(without.acknowledged, []);
    assert.ok(without.notes.some((n) => n.includes('not acknowledged')), JSON.stringify(without.notes));
  });
  it('fails a forged link, which acknowledges nothing', () => {
    const forged = link({ delivery_seq: 7, break_sequence: 3, acknowledged_at_sequence: 4 });
    forged.details.acknowledged_at_sequence = 5;
    const { findings, acknowledged } = check([...chainOf(6, 3), forged], keys, { chainLinks: true });
    assert.deepEqual(findings.map((f) => f.kind).sort(), ['bad_link', 'link_break']);
    assert.deepEqual(acknowledged, []);
  });
  it('does not acknowledge with a link that names another sequence', () => {
    const { findings, acknowledged } = check(
      [...chainOf(6, 3), link({ delivery_seq: 7, break_sequence: 4, acknowledged_at_sequence: 5 })],
      keys,
      { chainLinks: true },
    );
    assert.deepEqual(findings.map((f) => f.kind), ['link_break']);
    assert.deepEqual(acknowledged, []);
  });
  it('exits 0 on an acknowledged break and 1 on a forged link', () => {
    const dir = mkdtempSync(join(tmpdir(), 'verify-ack-'));
    const keyFile = join(dir, 'keys.json');
    writeFileSync(keyFile, JSON.stringify(golden.public_keys));
    const script = fileURLToPath(new URL('./verify.mjs', import.meta.url));
    const ok = join(dir, 'ok.ndjson');
    const events = [...chainOf(6, 3), link({ delivery_seq: 7, break_sequence: 3, acknowledged_at_sequence: 4 })];
    writeFileSync(ok, events.map((e) => JSON.stringify(e)).join('\n') + '\n');
    const run = spawnSync(process.execPath, [script, '--keys', keyFile, '--chain-links', ok]);
    assert.equal(run.status, 0, run.stdout.toString());
    assert.match(run.stdout.toString(), /acknowledged/);
    events[6].details.reason = 'changed';
    const bad = join(dir, 'bad.ndjson');
    writeFileSync(bad, events.map((e) => JSON.stringify(e)).join('\n') + '\n');
    assert.equal(spawnSync(process.execPath, [script, '--keys', keyFile, '--chain-links', bad]).status, 1);
  });
});
