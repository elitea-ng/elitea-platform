#!/usr/bin/env node
// verify.mjs: the receiver-side check of an Elitea audit export (ADR-0058
// decision 6 "Gap detection at the receiver", story E4.8b, issue 2663).
//
// Reads what a sink received (NDJSON, one event per line, or JSON arrays as
// the webhook json_array format posts them) and the published checkpoint
// public keys, and reports:
//
//   withheld range   a gap in delivery_seq (every delivered event takes the
//                    next value of the sink's one counter);
//   truncated tail   a signed checkpoint vouches for delivery_seq_high of a
//                    partition and the receiver holds no event of that
//                    partition with that value;
//   bad checkpoint   a chain.checkpoint whose signature does not verify, or
//                    whose key_id is not in the public key file;
//   bad link         a chain.link (a re-anchor after a chain break, E4.15a)
//                    whose signature does not verify; it acknowledges
//                    nothing;
//   repeated seq     one delivery_seq on two different events;
//   link break       (--chain-links, for an unfiltered sink of a platform
//                    deployment) a chained event whose prev_hash is not the
//                    hash of the event before it in its partition.
//
// A chain break that a chain.link with a valid signature acknowledges (its
// break_sequence names the break) is reported as acknowledged, not as a
// finding (E4.15b): a link break at that position, and a chain status
// broken_since=<that sequence> on the partition's events and checkpoints.
// The chain check resumes after the link's acknowledged_at_sequence, as the
// platform's verifiers do. A break with no valid link stays: a link break is
// a finding, a broken_since status a note that it is not acknowledged. On
// security_signal, whose sequence restarts every epoch, a link names a break
// by epoch and sequence: only a checkpoint's chain_status carries the epoch,
// so a ledger break seen on an event (no epoch) is never acknowledged. A
// link acknowledges a missing range at the next received row (where the
// platform records one) only when the receiver also holds the
// platform.chain_broken signal of that position with reason:row_missing:
// a link of a row that did not link never covers a gap that ends before it.
//
// It exits 0 when nothing is found, 1 on any finding, 2 on a usage error or
// a file it cannot read (a cut line, a bad key file).
// Node 20 or newer; standard library only.
//
//   node verify.mjs --keys checkpoint-public-keys.json [--from N] [--chain-links] FILE...

import { createPublicKey, verify as edVerify } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

// InputError is a file the script cannot read as an export or a key file:
// exit 2, never 1 (1 means findings).
export class InputError extends Error {}

export const CHECKPOINT_DOMAIN = 'elitea.audit.v1/chain.checkpoint';
export const LINK_DOMAIN = 'elitea.audit.v1/chain.link';

const optional = (v) => (v === undefined || v === null ? '' : String(v));

// checkpointBytes is the byte string a checkpoint's signature covers: the
// domain label and ten fields, each a 4-byte big-endian length and its UTF-8
// bytes, an absent field empty. The Go producer is
// services/elitea-main/internal/auditexport/checkpoint.go (CheckpointMessage).
export function checkpointBytes(event) {
  const d = event.details ?? {};
  const fields = [
    CHECKPOINT_DOMAIN,
    optional(event.source),
    optional(d.partition),
    optional(d.epoch),
    optional(d.head_hash),
    optional(d.length),
    optional(d.delivery_seq_high),
    optional(d.chain_status),
    optional(event.delivery_seq),
    optional(event.time),
    optional(d.key_id),
  ];
  const parts = [];
  for (const f of fields) {
    const bytes = Buffer.from(f, 'utf8');
    const len = Buffer.alloc(4);
    len.writeUInt32BE(bytes.length);
    parts.push(len, bytes);
  }
  return Buffer.concat(parts);
}

function lengthPrefixed(fields) {
  const parts = [];
  for (const f of fields) {
    const bytes = Buffer.from(f, 'utf8');
    const len = Buffer.alloc(4);
    len.writeUInt32BE(bytes.length);
    parts.push(len, bytes);
  }
  return Buffer.concat(parts);
}

// linkBytes is the byte string a chain.link's signature covers: the domain
// label and nine fields, length-prefixed as in checkpointBytes. The
// acknowledger, the signature and delivery_seq are not covered. The Go
// producer is services/elitea-main/internal/auditexport/chainlink.go
// (LinkMessage).
export function linkBytes(event) {
  const d = event.details ?? {};
  return lengthPrefixed([
    LINK_DOMAIN,
    optional(event.source),
    optional(d.partition),
    optional(d.epoch),
    optional(d.break_sequence),
    optional(d.acknowledged_epoch),
    optional(d.acknowledged_at_sequence),
    optional(d.reason),
    optional(event.time),
    optional(d.key_id),
  ]);
}

// loadKeys reads the public key file ({"keys":[{"id","public_key","created"}]},
// public_key a PEM SubjectPublicKeyInfo) into a Map of id to KeyObject.
export function loadKeys(text) {
  const parsed = JSON.parse(text);
  const out = new Map();
  for (const k of parsed.keys ?? []) {
    out.set(k.id, createPublicKey(k.public_key));
  }
  return out;
}

// verifyCheckpoint returns null when the checkpoint's signature verifies
// under the key it names, else the reason.
export function verifyCheckpoint(keys, event) {
  return verifySigned(keys, event, checkpointBytes(event));
}

// verifyLink returns null when the chain.link's signature verifies under the
// key it names, else the reason.
export function verifyLink(keys, event) {
  return verifySigned(keys, event, linkBytes(event));
}

function verifySigned(keys, event, message) {
  const d = event.details ?? {};
  const key = keys.get(d.key_id);
  if (!key) return `unknown key_id ${JSON.stringify(d.key_id ?? '')}`;
  let sig;
  try {
    sig = Buffer.from(String(d.signature ?? ''), 'base64');
  } catch {
    return 'signature is not base64';
  }
  if (sig.length !== 64) return 'signature is not an Ed25519 signature';
  return edVerify(null, message, key, sig) ? null : 'signature does not verify';
}

// parseEvents reads one received file: NDJSON, or JSON arrays (one per line
// or the whole file).
export function parseEvents(text) {
  const trimmed = text.trim();
  if (trimmed === '') return [];
  if (trimmed.startsWith('[')) {
    try {
      return JSON.parse(trimmed);
    } catch {
      // several arrays, one per line: fall through
    }
  }
  const out = [];
  for (const line of trimmed.split('\n')) {
    const l = line.trim();
    if (l === '') continue;
    const v = JSON.parse(l);
    if (Array.isArray(v)) out.push(...v);
    else out.push(v);
  }
  return out;
}

// partitionOf is the checkpoint partition an event belongs to.
function partitionOf(e) {
  // Schema 2: the admin chain that starts at the switch is the nil-GUID
  // partition; the old chain stays '0' and an event with no chain object is
  // an old row from before its chain.
  if (e.source === 'admin_audit') return e.chain?.partition ?? '0';
  if (e.source === 'run_step') return '*';
  if (e.event_type === 'chain.link') return e.details?.partition ?? '';
  return e.chain?.partition ?? '';
}

// check runs every check over the received events. from is the first
// delivery_seq the receiver is expected to hold (default: the lowest it
// holds). It returns { findings, notes, acknowledged }: acknowledged lists
// the chain breaks a valid chain.link acknowledged.
export function check(events, keys, { from, chainLinks = false } = {}) {
  const findings = [];
  const notes = [];
  const seqs = new Set();
  const owners = new Map(); // delivery_seq -> event_id
  const held = new Map(); // "<source>|<partition>" -> Set of delivery_seq
  for (const e of events) {
    if (e === null || typeof e !== 'object') {
      throw new InputError('an event is not a JSON object');
    }
    if (!Number.isInteger(e.delivery_seq)) continue;
    // A re-send of the same event keeps its event_id and its value; two
    // different events with one value are a numbering fault or a forgery.
    const owner = owners.get(e.delivery_seq);
    if (owner === undefined) owners.set(e.delivery_seq, e.event_id);
    else if (owner !== e.event_id) {
      findings.push({ kind: 'repeated_seq', message: `delivery_seq ${e.delivery_seq} carried by two events (${owner}, ${e.event_id})` });
    }
    seqs.add(e.delivery_seq);
    if (e.event_type === 'chain.checkpoint') continue;
    const k = `${e.source}|${partitionOf(e)}`;
    if (!held.has(k)) held.set(k, new Set());
    held.get(k).add(e.delivery_seq);
  }

  // Withheld ranges: gaps in delivery_seq.
  const sorted = [...seqs].sort((a, b) => a - b);
  if (sorted.length > 0) {
    let expect = from ?? sorted[0];
    for (const s of sorted) {
      if (s < expect) continue;
      if (s > expect) {
        findings.push({ kind: 'withheld_range', from: expect, to: s - 1, message: `delivery_seq ${expect}..${s - 1} not received` });
      }
      expect = s + 1;
    }
  }

  // Checkpoints: signature, then the tail they vouch for.
  let checkpoints = 0;
  const unavailable = new Set();
  for (const e of events) {
    if (e.event_type !== 'chain.checkpoint') continue;
    checkpoints++;
    const bad = verifyCheckpoint(keys, e);
    const where = `${e.source}/${e.details?.partition ?? ''} checkpoint at delivery_seq ${e.delivery_seq ?? '-'}`;
    if (bad) {
      findings.push({ kind: 'bad_checkpoint', message: `${where}: ${bad}` });
      continue;
    }
    const high = e.details?.delivery_seq_high;
    if (!Number.isInteger(high)) {
      unavailable.add(e.source);
      continue;
    }
    if (high === 0 || (from !== undefined && high < from)) continue;
    const k = `${e.source}|${e.details.partition}`;
    if (!held.get(k)?.has(high)) {
      findings.push({ kind: 'truncated_tail', message: `${where}: vouches for delivery_seq ${high}, which was not received` });
    }
    if (e.details.chain_status === 'deleted') {
      notes.push(`${where}: the chain ended because its project was deleted; nothing of this partition follows`);
    } else if (e.details.chain_status) {
      notes.push(`${where}: chain status ${e.details.chain_status}`);
    }
  }
  // Re-anchors: a signed acknowledgement of a break. The events after the
  // acknowledged position carry no chain status. Only a link whose
  // signature verifies acknowledges anything.
  const links = validLinks(events, keys, findings, notes);
  const acknowledged = [];
  const acknowledge = (k, link, how) => {
    if (!acknowledged.some((a) => a.link === link)) {
      acknowledged.push({ source: link.source, partition: link.partition, break_sequence: link.breakSeq, acknowledged_at_sequence: link.ackSeq, link });
    }
    notes.push(`${k}: break at chain sequence ${link.breakSeq} acknowledged (${how}); verified again from ${link.ackSeq + 1}`);
  };
  // Chain statuses: broken_since=<sequence> on an event or a checkpoint.
  const statuses = new Map();
  for (const e of events) {
    const status = e.event_type === 'chain.checkpoint' ? e.details?.chain_status : e.chain?.status;
    const m = /^broken_since=(\d+)$/.exec(status ?? '');
    if (!m) continue;
    const k = `${e.source}|${e.event_type === 'chain.checkpoint' ? e.details?.partition ?? '' : e.chain?.partition ?? ''}`;
    const epoch = e.event_type === 'chain.checkpoint' ? epochOf(e.details?.epoch) : null;
    statuses.set(`${k}|${epoch}|${m[1]}`, { k, epoch, seq: Number(m[1]) });
  }
  for (const { k, epoch, seq } of statuses.values()) {
    const link = links.get(k)?.find((l) => l.breakSeq === seq && sameEpoch(l, epoch));
    if (link) acknowledge(k, link, 'chain status broken_since');
    else notes.push(`${k}: chain broken since sequence ${seq}, not acknowledged by a valid chain.link`);
  }
  for (const source of unavailable) {
    notes.push(`sequence unavailable for stream ${source}: its events carry no delivery_seq (a producer from before delivery_seq on this stream); gaps are checked by the chain`);
  }
  if (checkpoints === 0) {
    notes.push('no chain.checkpoint received: a truncated tail cannot be told from a quiet stream');
  }

  // Chain links (an unfiltered sink only: a filtered one has gaps by design).
  if (chainLinks) {
    const chains = new Map();
    for (const e of events) {
      if (!e.chain || !Number.isInteger(e.chain.sequence)) continue;
      const k = `${e.source}|${e.chain.partition}`;
      if (!chains.has(k)) chains.set(k, new Map());
      chains.get(k).set(e.chain.sequence, e.chain);
    }
    const gaps = gapBreaks(events);
    for (const [k, rows] of chains) {
      checkChain(k, rows, links.get(k) ?? [], gaps, findings, acknowledge);
    }
  }
  return { findings, notes, acknowledged };
}

// validLinks verifies every chain.link: a forged one is a bad_link finding
// and acknowledges nothing. It returns the valid ones by
// "<source>|<partition>".
function validLinks(events, keys, findings, notes) {
  const out = new Map();
  for (const e of events) {
    if (e.event_type !== 'chain.link') continue;
    const d = e.details ?? {};
    const where = `${e.source}/${d.partition ?? ''} chain.link at delivery_seq ${e.delivery_seq ?? '-'}`;
    const bad = verifyLink(keys, e);
    if (bad) {
      findings.push({ kind: 'bad_link', message: `${where}: ${bad}` });
      continue;
    }
    const before = (d.acknowledged_epoch ?? 0) < (d.epoch ?? 0) ||
      ((d.acknowledged_epoch ?? 0) === (d.epoch ?? 0) && d.acknowledged_at_sequence < d.break_sequence);
    if (!Number.isInteger(d.break_sequence) || !Number.isInteger(d.acknowledged_at_sequence) || before) {
      findings.push({ kind: 'bad_link', message: `${where}: the acknowledged position is not at or after the break` });
      continue;
    }
    notes.push(`${where}: break at ${d.break_sequence} re-anchored at ${d.acknowledged_at_sequence} by ${d.acknowledged_by ?? 'unknown'}`);
    const k = `${e.source}|${d.partition ?? ''}`;
    if (!out.has(k)) out.set(k, []);
    out.get(k).push({ source: e.source, partition: d.partition, epoch: epochOf(d.epoch), breakSeq: d.break_sequence, ackSeq: d.acknowledged_at_sequence });
  }
  return out;
}

// STREAM_OF is the chain state stream of an envelope source.
const STREAM_OF = { admin_audit: 'admin_audit', run_step: 'run_steps', security_audit: 'security_audit', security_signal: 'security_signal' };

// gapBreaks are the missing-range breaks the platform recorded, from the
// received platform.chain_broken signals with reason:row_missing, as
// "<source>|<partition>|<sequence>".
function gapBreaks(events) {
  const out = new Set();
  for (const e of events) {
    if (e.signal?.type !== 'platform.chain_broken') continue;
    const labels = new Map((e.signal.labels ?? []).map((l) => [l.slice(0, l.indexOf(':')), l.slice(l.indexOf(':') + 1)]));
    if (labels.get('reason') !== 'row_missing' || labels.has('epoch')) continue;
    const source = Object.keys(STREAM_OF).find((s) => STREAM_OF[s] === labels.get('stream'));
    if (source) out.add(`${source}|${labels.get('partition')}|${labels.get('sequence')}`);
  }
  return out;
}

// epochOf is a signal ledger epoch, or null where there is none.
function epochOf(v) {
  return Number.isInteger(v) ? v : null;
}

// sameEpoch: link names a break seen in epoch (null: not known). A link
// without an epoch (every stream but security_signal) matches any; a ledger
// link matches only its own, known epoch.
function sameEpoch(link, epoch) {
  return link.epoch === null || link.epoch === epoch;
}

// checkChain checks one partition's received chain rows in sequence order.
// A break is the first position outside the chain: the missing sequence of
// a gap, or the row that does not link. A valid link whose break_sequence
// names it (or, after a gap, the next received row, when the platform
// recorded a missing range there: gaps) acknowledges it once, and the check
// resumes at the acknowledged row, which must have been received. The rows carry no
// epoch, so a ledger link (with one) acknowledges nothing here.
function checkChain(k, rows, links, gaps, findings, acknowledge) {
  const order = [...rows.keys()].sort((a, b) => a - b);
  const used = new Set();
  const resume = (at, observed) => {
    const names = (l) => l.breakSeq === at || (at < observed && l.breakSeq === observed && gaps.has(`${k}|${observed}`));
    const link = links.find((l) => !used.has(l) && sameEpoch(l, null) && names(l));
    if (!link) return -1;
    used.add(link);
    acknowledge(k, link, 'chain link break');
    const idx = order.indexOf(link.ackSeq);
    if (idx < 0) {
      findings.push({ kind: 'link_break', message: `${k}: the row acknowledged at chain sequence ${link.ackSeq} was not received` });
      return order.length;
    }
    return idx;
  };
  for (let i = 1; i < order.length; i++) {
    const prev = rows.get(order[i - 1]);
    const cur = rows.get(order[i]);
    let message;
    let at = order[i];
    if (order[i] !== order[i - 1] + 1) {
      at = order[i - 1] + 1;
      message = `${k}: chain sequence ${at}..${order[i] - 1} not received`;
    } else if (cur.prev_hash !== prev.hash) {
      message = `${k}: chain sequence ${order[i]} does not link to ${order[i - 1]}`;
    } else {
      continue;
    }
    const idx = resume(at, order[i]);
    if (idx < 0) {
      findings.push({ kind: 'link_break', message });
      continue;
    }
    // The loop compares the acknowledged row with the one after it next.
    i = idx;
  }
}

function usage(message) {
  process.stderr.write(`${message}\nusage: node verify.mjs --keys KEYS.json [--from N] [--chain-links] FILE...\n`);
  process.exit(2);
}

export function main(argv) {
  let keysPath;
  let from;
  let chainLinks = false;
  const files = [];
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === '--keys') keysPath = argv[++i];
    else if (a === '--from') from = Number.parseInt(argv[++i], 10);
    else if (a === '--chain-links') chainLinks = true;
    else if (a.startsWith('--')) usage(`unknown option ${a}`);
    else files.push(a);
  }
  if (!keysPath) usage('--keys is required');
  if (files.length === 0) usage('no input file');
  if (from !== undefined && !(from >= 1)) usage('--from must be a positive integer');
  let keys;
  let events;
  let result;
  try {
    keys = loadKeys(readFileSync(keysPath, 'utf8'));
  } catch (err) {
    usage(`cannot read the key file ${keysPath}: ${err.message}`);
  }
  try {
    events = files.flatMap((f) => {
      try {
        return parseEvents(readFileSync(f, 'utf8'));
      } catch (err) {
        throw new InputError(`${f}: ${err.message}`);
      }
    });
    result = check(events, keys, { from, chainLinks });
  } catch (err) {
    usage(`cannot read the export: ${err.message}`);
  }
  const { findings, notes } = result;
  for (const n of notes) process.stdout.write(`note: ${n}\n`);
  for (const f of findings) process.stdout.write(`FINDING ${f.kind}: ${f.message}\n`);
  process.stdout.write(`${events.length} events, ${findings.length} findings\n`);
  return findings.length === 0 ? 0 : 1;
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? '').href) {
  process.exit(main(process.argv.slice(2)));
}
