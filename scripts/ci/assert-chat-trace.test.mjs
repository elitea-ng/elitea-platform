// node --test scripts/ci/assert-chat-trace.test.mjs
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import { assertChatTrace, attrValue, markerProblems, parseSpans, PROVIDER_SPAN, traceProblems } from './assert-chat-trace.mjs';

const TRACE = '0af7651916cd43dd8448eb211c80319c';
const OTHER = '11111111111111111111111111111111';

function str(key, value) {
  return { key, value: { stringValue: value } };
}

// line answers one OTLP JSON export request of one service.
function line(service, spans) {
  return JSON.stringify({
    resourceSpans: [
      {
        resource: { attributes: [str('service.name', service)] },
        scopeSpans: [{ scope: { name: 'test' }, spans }],
      },
    ],
  });
}

function span(spanId, parentSpanId, name, attributes = [], traceId = TRACE) {
  return { traceId, spanId, parentSpanId, name, kind: 1, attributes };
}

// A complete turn: the client's span (not recorded) -> main server span ->
// main client span to the gateway -> gateway server span -> provider span;
// the worker's run span under main.
function complete() {
  return [
    line('elitea-main', [span('a000000000000001', 'b7ad6b7169203331', 'POST /messages'), span('a000000000000002', 'a000000000000001', 'elitea.llm.v1.LLMService/Chat')]),
    line('elitea-worker-rust', [span('c000000000000001', 'a000000000000001', 'agent.run')]),
    line('elitea-llm-gateway', [
      span('d000000000000001', 'a000000000000002', 'elitea.llm.v1.LLMService/Chat'),
      span('d000000000000002', 'd000000000000001', PROVIDER_SPAN, [str('elitea.provider', 'openai'), str('elitea.outcome', 'ok')]),
    ]),
  ].join('\n');
}

test('a complete turn passes', () => {
  assert.deepEqual(assertChatTrace(complete(), { traceId: TRACE, markers: ['TRACEMARKERX'] }), []);
});

test('the trace id is matched without regard to case', () => {
  assert.deepEqual(assertChatTrace(complete(), { traceId: TRACE.toUpperCase() }), []);
});

test('a missing service is named', () => {
  const text = complete().split('\n').filter((l) => !l.includes('worker')).join('\n');
  const problems = traceProblems(parseSpans(text), TRACE);
  assert.equal(problems.length, 1);
  assert.match(problems[0], /no worker span/);
});

test('no span of the trace at all', () => {
  assert.deepEqual(traceProblems(parseSpans(complete()), OTHER), [`no span of trace ${OTHER} was recorded`]);
});

test('a missing provider span fails', () => {
  const text = complete().replace(PROVIDER_SPAN, 'something.else');
  assert.ok(traceProblems(parseSpans(text), TRACE).some((p) => p.includes(`no ${PROVIDER_SPAN} span`)));
});

test('a provider span whose parent is not a gateway span fails', () => {
  const text = complete().replace('"parentSpanId":"d000000000000001"', '"parentSpanId":"a000000000000002"');
  assert.ok(traceProblems(parseSpans(text), TRACE).some((p) => p.includes('not a gateway span')));
});

test('a provider span in another service does not count', () => {
  const text = [
    line('elitea-main', [span('a000000000000001', '', 'POST /messages'), span('a000000000000009', 'a000000000000001', PROVIDER_SPAN)]),
    line('elitea-worker-rust', [span('c000000000000001', 'a000000000000001', 'agent.run')]),
    line('elitea-llm-gateway', [span('d000000000000001', 'a000000000000001', 'elitea.llm.v1.LLMService/Chat')]),
  ].join('\n');
  assert.ok(traceProblems(parseSpans(text), TRACE).some((p) => p.includes(`no ${PROVIDER_SPAN} span of the gateway`)));
});

test('a gateway span that starts its own trace root fails', () => {
  const rooted = [
    line('elitea-main', [span('a000000000000001', '', 'POST /messages')]),
    line('elitea-worker-rust', [span('c000000000000001', 'a000000000000001', 'agent.run')]),
    line('elitea-llm-gateway', [span('d000000000000001', '', 'elitea.llm.v1.LLMService/Chat'), span('d000000000000002', 'd000000000000001', PROVIDER_SPAN)]),
  ].join('\n');
  assert.ok(traceProblems(parseSpans(rooted), TRACE).some((p) => p.includes('did not continue')));
});

test('a planted marker in an attribute of any trace fails', () => {
  const leaked = [complete(), line('elitea-llm-gateway', [span('e000000000000001', '', 'x', [str('prompt', 'say TRACEMARKERX now')], OTHER)])].join('\n');
  const problems = assertChatTrace(leaked, { traceId: TRACE, markers: ['TRACEMARKERX'] });
  assert.equal(problems.length, 1);
  assert.match(problems[0], /planted marker "TRACEMARKERX"/);
});

test('a planted marker in an event, a span name or the resource fails', () => {
  const withEvent = span('e000000000000002', 'd000000000000001', 'ok');
  withEvent.events = [{ name: 'exception', attributes: [str('exception.message', 'key sk-MARK1')] }];
  const spans = parseSpans([
    line('elitea-llm-gateway', [withEvent, span('e000000000000003', '', 'call MARK2')]),
    JSON.stringify({ resourceSpans: [{ resource: { attributes: [str('service.name', 'x'), str('host', 'MARK3')] }, scopeSpans: [{ spans: [span('e000000000000004', '', 'y')] }] }] }),
  ].join('\n'));
  const problems = markerProblems(spans, ['MARK1', 'MARK2', 'MARK3']);
  assert.equal(problems.length, 3, problems.join('\n'));
});

test('empty markers are ignored', () => {
  assert.deepEqual(markerProblems(parseSpans(complete()), ['', null]), []);
});

test('a line that is not JSON names its number', () => {
  assert.throws(() => parseSpans(`${complete()}\n{nope`), /line 4 of the recorder file is not JSON/);
});

test('a malformed trace id in the handoff is refused', () => {
  assert.match(assertChatTrace(complete(), { traceId: 'abc' })[0], /not 32 hex/);
});

test('attrValue reads every OTLP value form', () => {
  assert.equal(attrValue({ stringValue: 'a' }), 'a');
  assert.equal(attrValue({ intValue: '3' }), '3');
  assert.equal(attrValue({ boolValue: true }), true);
  assert.deepEqual(attrValue({ arrayValue: { values: [{ stringValue: 'x' }] } }), ['x']);
  assert.deepEqual(attrValue({ kvlistValue: { values: [{ key: 'k', value: { doubleValue: 1.5 } }] } }), { k: 1.5 });
});

// The two recorders write one format (ADR-0058 E8.21b, issue 3412): the
// compose collector's file exporter (testdata/collector.jsonl is a line the
// collector wrote) and the native legs' deploy/e2e-span-recorder
// (testdata/recorder.jsonl is the line it writes for the same request, held
// to the program by its Go test). One parser reads both, to the same spans.
test('the collector line and the native recorder line parse to the same spans', () => {
  const dir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../deploy/e2e-span-recorder/testdata');
  const collector = parseSpans(fs.readFileSync(path.join(dir, 'collector.jsonl'), 'utf8'));
  const recorder = parseSpans(fs.readFileSync(path.join(dir, 'recorder.jsonl'), 'utf8'));
  assert.deepEqual(recorder, collector);
  assert.deepEqual(
    collector.map((s) => [s.service, s.traceId, s.spanId, s.parentSpanId, s.name]),
    [
      ['elitea-main', TRACE, 'a000000000000001', 'b7ad6b7169203331', 'POST /messages'],
      ['elitea-llm-gateway', TRACE, 'd000000000000002', 'a000000000000001', PROVIDER_SPAN],
    ],
  );
  assert.equal(attrValue(collector[0].raw.attributes.find((a) => a.key === 'http.status_code').value), '200');
});
