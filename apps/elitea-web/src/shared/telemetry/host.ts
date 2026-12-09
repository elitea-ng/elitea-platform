/**
 * The desktop host the telemetry code talks to (`telemetry_level`,
 * `telemetry_set_level`, `telemetry_dump_preview`, `telemetry_send_dump`,
 * ADR-0058 E9.4a, E9.4b, E9.6): the Tauri host in the desktop build, nothing
 * on the web. The desktop dev harness, which runs in a browser tab, hands in
 * its fake host here.
 */
import { tauriInvoke, type HostInvoke } from '@/shared/desktop/hostBridge';

let harnessHost: HostInvoke | undefined;

/** DEV ONLY: the harness's fake host (`entries/desktop/devHarnessTelemetry.ts`). */
export function setTelemetryHost(invoke: HostInvoke | undefined): void {
  harnessHost = invoke;
}

/** The host's `invoke` in the desktop build; `undefined` on the web. */
export function telemetryHost(): HostInvoke | undefined {
  if (import.meta.env.MODE !== 'desktop') return undefined;
  return harnessHost ?? tauriInvoke();
}
