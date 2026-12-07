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
  new URL('../../libs/jsonschema/audit/v1/fixtures/chain_checkpoint_signature.golden.json', import.meta.url),
);
const golden = JSON.parse(readFileSync(fixturePath, 'utf8'));
const linkGolden = JSON.parse(
  readFileSync(fileURLToPath(new URL('../../libs/jsonschema/audit/v1/fixtures/chain_link_signature.golden.json', import.meta.url)), 'utf8'),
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
