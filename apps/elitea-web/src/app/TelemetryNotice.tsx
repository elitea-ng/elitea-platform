/**
 * The one-time notice about error reports (ADR-0058 E9.6,
 * `features/client-telemetry`), once a session exists: on the web and in the
 * desktop build, where `App` runs after the first sign-in. Lazy-loaded by
 * `App`, so it stays out of the initial chunk; its link opens Settings ›
 * Privacy through the app's router (the notice sits outside the router's
 * tree, beside the theme sync).
 */
import type { AnyRouter } from '@tanstack/react-router';

import { TelemetryFirstRunNotice } from '@/features/client-telemetry';

export default function TelemetryNotice({ router }: { readonly router: AnyRouter }): React.JSX.Element {
  return <TelemetryFirstRunNotice onOpenSettings={() => void router.navigate({ to: '/settings/privacy' })} />;
}
