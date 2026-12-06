/**
 * The client error report and its scrubber (ADR-0058 §12, E9.2): one
 * implementation for web, desktop and mobile. A reporter builds a report,
 * passes it through {@link scrubReport} and sends only what comes back.
 *
 * The report is a closed shape (the payload of E9.1b): the error class and
 * message, the stack, app and OS version, the client platform, the route
 * template, the support reference of the failed call and a bounded list of
 * breadcrumbs of allowlisted types. Every other field, and so every field
 * that could hold conversation content (a chat message, a prompt, tool
 * arguments, a file's text), is dropped, not scrubbed: a free-text field
 * outside the shape never leaves the device.
 */

import { cutToBytes, scrubRoute, scrubText, utf8Length } from './scrubText';

/** The fixed bounds, in UTF-8 bytes (the server's, E9.1b). */
export const TELEMETRY_BOUNDS = {
  body: 16 * 1024,
  message: 1024,
  stack: 8 * 1024,
  breadcrumbs: 20,
  errorClass: 128,
  version: 64,
  route: 256,
} as const;

/** The breadcrumb types a report may carry; any other breadcrumb is dropped. */
export const BREADCRUMB_TYPES = ['navigation', 'request', 'lifecycle', 'error'] as const;
export type BreadcrumbType = (typeof BREADCRUMB_TYPES)[number];

const METHODS = ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS'] as const;
export type BreadcrumbMethod = (typeof METHODS)[number];

/** One breadcrumb: what happened before the error, never what was said. */
export interface TelemetryBreadcrumb {
  readonly type: BreadcrumbType;
  /** When, as an ISO 8601 time. */
  readonly at?: string;
  /** The route template of a navigation or request (see {@link scrubRoute}). */
  readonly route?: string;
  readonly method?: BreadcrumbMethod;
  /** A request's HTTP status. */
  readonly status?: number;
  /** A stable error code (`rate_limited`, `local_tools.denied`). */
  readonly code?: string;
}

/** The report as it is sent. */
export interface TelemetryReport {
  readonly error_class: string;
  /** The error message after scrubbing, at most 1 KiB. */
  readonly message: string;
  /** The stack after scrubbing, at most 8 KiB. */
  readonly stack?: string;
  readonly app_version: string;
  /** The client platform (`web`, `macos`, `ios`, ...). */
  readonly platform: string;
  readonly os_version?: string;
  /** The route template, never a full URL. */
  readonly route?: string;
  /** The support reference of the failed call: 32 lower-case hex characters. */
  readonly support_reference?: string;
  /** At most 20, the newest kept. */
  readonly breadcrumbs?: readonly TelemetryBreadcrumb[];
}

/** What a reporter hands in: any object; only the report's fields are read. */
export type TelemetryReportInput = object;

type Fields = { readonly [field: string]: unknown };

const PLATFORM = /^[a-z0-9_-]{1,32}$/;
const SUPPORT_REFERENCE = /^[0-9a-f]{32}$/;
const ISO_TIME = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d{1,9})?)?(?:Z|[+-]\d{2}:\d{2})$/;
const CODE = /^[a-z0-9_.]{1,64}$/;

function text(value: unknown): string | undefined {
  return typeof value === 'string' ? value : undefined;
}

function bounded(value: unknown, maxBytes: number): string | undefined {
  const raw = text(value);
  return raw === undefined ? undefined : cutToBytes(scrubText(raw), maxBytes);
}

function isOneOf<T extends string>(values: readonly T[], value: unknown): value is T {
  return typeof value === 'string' && (values as readonly string[]).includes(value);
}

function scrubBreadcrumb(input: unknown): TelemetryBreadcrumb | undefined {
  if (typeof input !== 'object' || input === null) return undefined;
  const crumb = input as Fields;
  const type = crumb['type'];
  if (!isOneOf(BREADCRUMB_TYPES, type)) return undefined;
  const out: { -readonly [K in keyof TelemetryBreadcrumb]: TelemetryBreadcrumb[K] } = { type };
  const at = text(crumb['at']);
  if (at !== undefined && ISO_TIME.test(at)) out.at = at;
  const route = text(crumb['route']);
  if (route !== undefined) out.route = cutToBytes(scrubRoute(route), TELEMETRY_BOUNDS.route);
  const method = crumb['method'];
  if (isOneOf(METHODS, method)) out.method = method;
  const status = crumb['status'];
  if (typeof status === 'number' && Number.isInteger(status) && status >= 100 && status <= 599) out.status = status;
  const code = text(crumb['code']);
  if (code !== undefined && CODE.test(code)) out.code = code;
  return out;
}

function bodyBytes(report: TelemetryReport): number {
  return utf8Length(JSON.stringify(report));
}

/**
 * The report with every rule applied: the fields outside the shape dropped,
 * every string scrubbed ({@link scrubText}) and cut to its bound, the
 * breadcrumbs filtered to the allowlist and the newest 20, and the whole body
 * kept under 16 KiB (the oldest breadcrumbs go first, then the stack). A
 * report that holds nothing sensitive comes back equal, except for the bounds.
 */
export function scrubReport(report: TelemetryReportInput): TelemetryReport {
  const input = report as Fields;
  const platform = text(input['platform']);
  const out: { -readonly [K in keyof TelemetryReport]: TelemetryReport[K] } = {
    error_class: bounded(input['error_class'], TELEMETRY_BOUNDS.errorClass) ?? 'Error',
    message: bounded(input['message'], TELEMETRY_BOUNDS.message) ?? '',
    app_version: bounded(input['app_version'], TELEMETRY_BOUNDS.version) ?? '',
    platform: platform !== undefined && PLATFORM.test(platform) ? platform : 'unknown',
  };
  const stack = bounded(input['stack'], TELEMETRY_BOUNDS.stack);
  if (stack !== undefined) out.stack = stack;
  const osVersion = bounded(input['os_version'], TELEMETRY_BOUNDS.version);
  if (osVersion !== undefined) out.os_version = osVersion;
  const route = text(input['route']);
  if (route !== undefined) out.route = cutToBytes(scrubRoute(route), TELEMETRY_BOUNDS.route);
  const reference = text(input['support_reference']);
  if (reference !== undefined && SUPPORT_REFERENCE.test(reference)) out.support_reference = reference;
  const crumbs = input['breadcrumbs'];
  if (Array.isArray(crumbs)) {
    const kept = crumbs.map(scrubBreadcrumb).filter((crumb): crumb is TelemetryBreadcrumb => crumb !== undefined);
    out.breadcrumbs = kept.slice(-TELEMETRY_BOUNDS.breadcrumbs);
  }
  while (bodyBytes(out) > TELEMETRY_BOUNDS.body && out.breadcrumbs !== undefined && out.breadcrumbs.length > 0) {
    out.breadcrumbs = out.breadcrumbs.slice(1);
  }
  if (bodyBytes(out) > TELEMETRY_BOUNDS.body) delete out.stack;
  return out;
}
