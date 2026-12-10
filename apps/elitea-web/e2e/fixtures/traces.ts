/**
 * Reading the CI trace recorder from a Playwright journey (ADR-0058 E8.21,
 * issue 2693).
 *
 * On compose the recorder is the stack's OpenTelemetry collector with a file
 * exporter (deploy/otel-collector-recorder.yaml, mounted by
 * deploy/docker-compose.trace-recorder.yml, owned by E8.4); on the native
 * legs it is the collector's stand-in deploy/e2e-span-recorder (E8.21b,
 * issue 3412). Both write every span they receive as OTLP JSON in the
 * collector file exporter's format, one export request per line
 * (deploy/e2e-span-recorder/testdata/collector.jsonl is a line the collector
 * wrote, and both writers are held to it). scripts/chat-stream-e2e.sh creates
 * that file and names it to the journey in `E2E_TRACE_SPANS_FILE` (inside the
 * Playwright container, the file is mounted read-only). No variable: the
 * recorder is off for the run.
 *
 * The file is read with `fs`, outside the page: a page-side read would go
 * through Playwright's auto-waiting, which hides how long the spans took to
 * arrive. The recorder batches (1 s), so a reader polls with a bound
 * (`expect.poll`) and never sleeps a fixed time.
 */
import fs from 'node:fs';

/** The environment variable naming the recorder's file. */
export const TRACE_SPANS_FILE_ENV = 'E2E_TRACE_SPANS_FILE';

/** The gateway's provider-call span (services/elitea-llm-gateway/internal/llmproxy/provider_span.go). */
export const PROVIDER_SPAN = 'llm.provider_call';

/** The services of the chain, by a fragment of their resource's service.name. */
export const SERVICES = { main: 'elitea-main', worker: 'worker', gateway: 'llm-gateway' } as const;

export interface RecordedSpan {
  readonly service: string;
  readonly traceId: string;
  readonly spanId: string;
  readonly parentSpanId: string;
  readonly name: string;
  /** The span and its resource as recorded, for the content checks. */
  readonly raw: unknown;
}

interface OtlpAttribute {
  key?: string;
  value?: { stringValue?: string };
}
interface OtlpSpan {
  traceId?: string;
  spanId?: string;
  parentSpanId?: string;
  name?: string;
}
interface OtlpExport {
  resourceSpans?: { resource?: { attributes?: OtlpAttribute[] }; scopeSpans?: { spans?: OtlpSpan[] }[] }[];
}

/** The recorder's file name, or undefined when the stack runs no recorder. */
export function traceSpansFile(): string | undefined {
  const file = process.env[TRACE_SPANS_FILE_ENV];
  return file !== undefined && file !== '' ? file : undefined;
}

/** Every span of the recorder's text; a line that is not JSON throws, naming its number. */
export function parseSpans(text: string): RecordedSpan[] {
  const spans: RecordedSpan[] = [];
  text.split('\n').forEach((line, index) => {
    if (line.trim() === '') return;
    let request: OtlpExport;
    try {
      request = JSON.parse(line) as OtlpExport;
    } catch (err) {
      throw new Error(`line ${index + 1} of the recorder file is not JSON: ${String(err)}`);
    }
    for (const resourceSpans of request.resourceSpans ?? []) {
      const resource = resourceSpans.resource ?? {};
      const service = resource.attributes?.find((a) => a.key === 'service.name')?.value?.stringValue ?? '';
      for (const scope of resourceSpans.scopeSpans ?? []) {
        for (const span of scope.spans ?? []) {
          spans.push({
            service,
            traceId: (span.traceId ?? '').toLowerCase(),
            spanId: (span.spanId ?? '').toLowerCase(),
            parentSpanId: (span.parentSpanId ?? '').toLowerCase(),
            name: span.name ?? '',
            raw: { span, resource },
          });
        }
      }
    }
  });
  return spans;
}

/** The spans of the recorder's file now; none when it does not exist yet. */
export function readRecordedSpans(file: string): RecordedSpan[] {
  return fs.existsSync(file) ? parseSpans(fs.readFileSync(file, 'utf8')) : [];
}

/** The size of the recorder's file, to tell when it stopped growing. */
export function recorderFileSize(file: string): number {
  return fs.existsSync(file) ? fs.statSync(file).size : 0;
}

/** `span` and its parents in the trace, nearest first, ending at the first parent that was not recorded. */
export function ancestry(spans: readonly RecordedSpan[], span: RecordedSpan): RecordedSpan[] {
  const byId = new Map(spans.filter((s) => s.traceId === span.traceId).map((s) => [s.spanId, s]));
  const chain = [span];
  const seen = new Set([span.spanId]);
  let parent = byId.get(span.parentSpanId);
  while (parent !== undefined && !seen.has(parent.spanId)) {
    chain.push(parent);
    seen.add(parent.spanId);
    parent = byId.get(parent.parentSpanId);
  }
  return chain;
}

/** The index of the first span of `service` in `chain` at or after `from`, or -1. */
function indexOfService(chain: readonly RecordedSpan[], service: string, from: number): number {
  for (let i = from; i < chain.length; i++) {
    if (chain[i]?.service.includes(service)) return i;
  }
  return -1;
}

/** The problems of one provider-call span's chain; none when it is complete. */
function providerChainProblems(
  inTrace: readonly RecordedSpan[],
  provider: RecordedSpan,
  browserSpanId: string,
): string[] {
  const chain = ancestry(inTrace, provider);
  const named = chain.map((s) => `${s.service}:${s.name}`).join(' <- ');
  const gateway = indexOfService(chain, SERVICES.gateway, 1);
  const worker = gateway < 0 ? -1 : indexOfService(chain, SERVICES.worker, gateway + 1);
  const main = worker < 0 ? -1 : indexOfService(chain, SERVICES.main, worker + 1);
  const problems: string[] = [];
  if (gateway !== 1) problems.push(`the provider span's parent is not a gateway span: ${named}`);
  if (worker < 0) problems.push(`no worker span is an ancestor of the gateway span: ${named}`);
  if (main < 0) problems.push(`no elitea-main span is an ancestor of the worker span: ${named}`);
  const root = chain[chain.length - 1];
  if (root === undefined || !root.service.includes(SERVICES.main) || root.parentSpanId !== browserSpanId) {
    problems.push(
      `the chain does not end at elitea-main's server span under the browser's span ${browserSpanId}: ${named}`,
    );
  }
  return problems;
}

/**
 * The problems of one chat turn's trace; none when it is complete: ONE trace
 * id, the browser's, covers a provider-call span whose parents run through a
 * gateway span, then a worker span, then elitea-main's server span, whose
 * parent is the span id the browser sent in its `traceparent`.
 *
 * The trace may hold other provider calls too (a model call elitea-main makes
 * itself inside the traced request has no worker span), and the recorder
 * writes spans in no set order. So the turn is complete when ANY of the
 * gateway's provider spans has the full chain; the problems reported are
 * every candidate's, only when none has it.
 */
export function chatTraceProblems(
  spans: readonly RecordedSpan[],
  browser: { traceId: string; spanId: string },
): string[] {
  const traceId = browser.traceId.toLowerCase();
  const browserSpanId = browser.spanId.toLowerCase();
  const inTrace = spans.filter((s) => s.traceId === traceId);
  if (inTrace.length === 0) return [`no span of the browser's trace ${traceId} was recorded`];
  const providers = inTrace.filter((s) => s.name === PROVIDER_SPAN && s.service.includes(SERVICES.gateway));
  if (providers.length === 0) return [`trace ${traceId} has no ${PROVIDER_SPAN} span of the gateway yet`];
  const problems: string[] = [];
  for (const provider of providers) {
    const own = providerChainProblems(inTrace, provider, browserSpanId);
    if (own.length === 0) return [];
    problems.push(...own);
  }
  return problems;
}

/** One problem per span (of any trace) whose name, attributes, events, links or resource hold a planted value. */
export function plantedValueProblems(spans: readonly RecordedSpan[], planted: readonly string[]): string[] {
  const problems: string[] = [];
  for (const span of spans) {
    const text = JSON.stringify(span.raw);
    for (const value of planted) {
      if (value !== '' && text.includes(value)) {
        problems.push(`span ${span.name} (${span.service}, trace ${span.traceId}) holds a planted value`);
      }
    }
  }
  return problems;
}

/** The trace id and span id of a W3C `traceparent`, or undefined when it is not one. */
export function parseTraceparent(header: string | undefined): { traceId: string; spanId: string } | undefined {
  const match = /^00-([0-9a-f]{32})-([0-9a-f]{16})-0[01]$/.exec(header ?? '');
  if (match?.[1] === undefined || match[2] === undefined) return undefined;
  return { traceId: match[1], spanId: match[2] };
}
