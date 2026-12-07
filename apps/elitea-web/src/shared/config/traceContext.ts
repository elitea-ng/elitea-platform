import { getConfig } from './get-config';

/**
 * Whether the deployment turned client trace context on (ADR-0058 E8.13a,
 * issue 2449): the `client_trace_context` key of `/app/config.js`. When on,
 * the HTTP client sends a W3C `traceparent` with every API request
 * (`HttpConfig.tracingEnabled`), so an operator can follow one request from
 * the browser through Main.
 *
 * Off by default, and off for anything but `true` or the string `"true"`
 * (docker-entrypoint.sh writes strings): an unclear value must not start
 * sending headers a deployment did not ask for. Off when the configuration
 * did not resolve.
 */
export function clientTraceContextEnabled(): boolean {
  const result = getConfig();
  if (result.status !== 'ok') return false;
  const value = result.config.client_trace_context;
  return value === true || value === 'true';
}
