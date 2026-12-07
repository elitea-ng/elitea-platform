#!/usr/bin/env node
// One chat turn makes one trace (ADR-0058 E8.4, issue 2437).
//
// Reads the spans the CI trace recorder wrote (deploy/otel-collector-recorder.yaml:
// the collector's file exporter, OTLP JSON, one export request per line) and
// the handoff the chat journey wrote (apps/elitea-web/e2e/streaming/chat.trace.spec.ts:
// the trace id the turn was started with and the markers planted in it).
// It asserts:
//
//   - the trace holds spans of elitea-main, the worker and the LLM gateway;
//   - the gateway's provider span (`llm.provider_call`) is in the trace, and
//     its parent is a span of the gateway;
//   - no span of ANY trace in the file, in its name, attributes, events or
//     links, or in its resource, holds a planted marker.
//
//   node scripts/ci/assert-chat-trace.mjs --spans <recorder file> --handoff <handoff file> [--marker <text>]...
//
// The recorder flushes in batches: the command retries for --wait seconds
// (default 30) while the trace is not yet complete. A marker failure never
// waits. When the trace looks complete, it waits SETTLE_MS more and checks
// the whole file again, so a span that reached the file late is searched too.

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const PROVIDER_SPAN = 'llm.provider_call';

// How long to wait after the trace looks complete before the last check:
// past the recorder's batch timeout (1s, deploy/otel-collector-recorder.yaml)
// with a margin.
export const SETTLE_MS = 3000;

// The services, by the service.name of their resource. A service matches
// when its name contains the fragment.
export const SERVICES = {
  main: 'elitea-main',
  worker: 'worker',
  gateway: 'llm-gateway',
};

/** attrValue answers the JS value of an OTLP JSON AnyValue. */
export function attrValue(v) {
  if (v === null || typeof v !== 'object') return v;
  if ('stringValue' in v) return v.stringValue;
  if ('intValue' in v) return v.intValue;
  if ('doubleValue' in v) return v.doubleValue;
  if ('boolValue' in v) return v.boolValue;
  if ('bytesValue' in v) return v.bytesValue;
  if ('arrayValue' in v) return (v.arrayValue.values ?? []).map(attrValue);
  if ('kvlistValue' in v) return Object.fromEntries((v.kvlistValue.values ?? []).map((kv) => [kv.key, attrValue(kv.value)]));
  return undefined;
}

/**
 * parseSpans reads the recorder's file text: one OTLP JSON export request
 * per non-empty line. It answers a flat list of
 * {service, traceId, spanId, parentSpanId, name, raw, resource}.
 * A line that is not JSON throws, naming its number.
 */
export function parseSpans(text) {
  const out = [];
  const lines = text.split('\n');
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].trim();
    if (!line) continue;
    let req;
    try {
      req = JSON.parse(line);
    } catch (err) {
      throw new Error(`line ${i + 1} of the recorder file is not JSON: ${err.message}`);
    }
    for (const rs of req.resourceSpans ?? []) {
      const resource = rs.resource ?? {};
      const service = String(
        attrValue((resource.attributes ?? []).find((a) => a.key === 'service.name')?.value) ?? '',
      );
      for (const ss of rs.scopeSpans ?? []) {
        for (const span of ss.spans ?? []) {
          out.push({
            service,
            traceId: String(span.traceId ?? '').toLowerCase(),
            spanId: String(span.spanId ?? '').toLowerCase(),
            parentSpanId: String(span.parentSpanId ?? '').toLowerCase(),
            name: String(span.name ?? ''),
            raw: span,
            resource,
          });
        }
      }
    }
  }
  return out;
}

/** markerProblems answers one problem per span that holds a marker. */
export function markerProblems(spans, markers) {
  const problems = [];
  const wanted = markers.filter((m) => typeof m === 'string' && m.length > 0);
  for (const s of spans) {
    const text = JSON.stringify({ span: s.raw, resource: s.resource });
    for (const m of wanted) {
      if (text.includes(m)) {
        problems.push(`span ${s.name} (${s.service}, trace ${s.traceId}) holds the planted marker ${JSON.stringify(m)}`);
      }
    }
  }
  return problems;
}

/** traceProblems answers the problems of the trace traceId; none when it is complete. */
export function traceProblems(spans, traceId) {
  const id = traceId.toLowerCase();
  const inTrace = spans.filter((s) => s.traceId === id);
  if (inTrace.length === 0) return [`no span of trace ${id} was recorded`];
  const problems = [];
  const of = (fragment) => inTrace.filter((s) => s.service.includes(fragment));
  for (const [label, fragment] of Object.entries(SERVICES)) {
    if (of(fragment).length === 0) {
      const seen = [...new Set(inTrace.map((s) => s.service))].sort();
      problems.push(`trace ${id} has no ${label} span (service.name containing "${fragment}"); services seen: ${seen.join(', ') || 'none'}`);
    }
  }
  const gateway = of(SERVICES.gateway);
  const providers = gateway.filter((s) => s.name === PROVIDER_SPAN);
  if (providers.length === 0) {
    problems.push(`trace ${id} has no ${PROVIDER_SPAN} span of the gateway`);
  }
  const gatewayIds = new Set(gateway.map((s) => s.spanId));
  for (const p of providers) {
    if (!gatewayIds.has(p.parentSpanId) || p.parentSpanId === p.spanId) {
      problems.push(`the ${PROVIDER_SPAN} span ${p.spanId} has parent ${p.parentSpanId || 'none'}, which is not a gateway span of the trace`);
    }
  }
  // A gateway span other than the provider span must itself be a child of a
  // span in the trace (main's client span), never a root of its own.
  const ids = new Set(inTrace.map((s) => s.spanId));
  for (const g of gateway) {
    if (g.name === PROVIDER_SPAN) continue;
    if (!g.parentSpanId || !ids.has(g.parentSpanId)) {
      problems.push(`the gateway span ${g.name} (${g.spanId}) has no parent in the trace: the gateway did not continue main's trace`);
    }
  }
  return problems;
}

/** assertChatTrace answers every problem of the recorder text for the handoff. */
export function assertChatTrace(text, { traceId, markers = [] }) {
  if (!/^[0-9a-f]{32}$/i.test(traceId ?? '')) return [`the handoff trace id ${JSON.stringify(traceId)} is not 32 hex characters`];
  const spans = parseSpans(text);
  return [...markerProblems(spans, markers), ...traceProblems(spans, traceId)];
}

function parseArgs(argv) {
  const args = { markers: [], wait: 30 };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    const next = () => {
      if (i + 1 >= argv.length) throw new Error(`${a} needs a value`);
      return argv[++i];
    };
    if (a === '--spans') args.spans = next();
    else if (a === '--handoff') args.handoff = next();
    else if (a === '--marker') args.markers.push(next());
    else if (a === '--wait') args.wait = Number(next());
    else throw new Error(`unknown argument ${a}`);
  }
  if (!args.spans || !args.handoff) throw new Error('--spans and --handoff are required');
  if (!Number.isFinite(args.wait) || args.wait < 0) throw new Error('--wait must be a number of seconds');
  return args;
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  const handoff = JSON.parse(fs.readFileSync(args.handoff, 'utf8'));
  const markers = [...(handoff.markers ?? []), ...args.markers];
  const deadline = Date.now() + args.wait * 1000;
  const read = () => (fs.existsSync(args.spans) ? fs.readFileSync(args.spans, 'utf8') : '');
  let problems;
  for (;;) {
    problems = assertChatTrace(read(), { traceId: handoff.traceId, markers });
    const markerFailure = problems.some((p) => p.includes('planted marker'));
    if (problems.length === 0 || markerFailure || Date.now() >= deadline) break;
    await new Promise((r) => setTimeout(r, 2000));
  }
  if (problems.length === 0) {
    // The trace looks complete, but the recorder batches (1s): a span that
    // ended last may not be in the file yet. Wait past the batch timeout and
    // check the whole file again, so a late span is searched for markers too.
    await new Promise((r) => setTimeout(r, SETTLE_MS));
    problems = assertChatTrace(read(), { traceId: handoff.traceId, markers });
  }
  for (const p of problems) console.error(`::error::${p}`);
  if (problems.length > 0) process.exit(1);
  console.log(`trace ${handoff.traceId}: main, worker and gateway spans, the provider span under the gateway span, no planted marker in any span`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((err) => {
    console.error(`::error::assert-chat-trace: ${err.message}`);
    process.exit(2);
  });
}
