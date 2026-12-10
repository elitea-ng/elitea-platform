/**
 * Provides the image host policy of rendered markdown to the signed-in app
 * (ADR-0058 E3.11b, issue 2384): `markdown_image_mode` and
 * `markdown_image_hosts` of the platform settings (issue 2658), read through
 * the generated hook that the other settings consumers share, so the request
 * is made once.
 *
 * Until the settings have been read (and with no session, when they are not
 * read at all) the policy is closed: only the deployment's own origins and
 * `data:` images load. Every signed-in role may read the route (it answers
 * only 401), and the chat already reads it under the same query key. A
 * transient failure is retried by the app's query defaults
 * (`app/providers/queryClient.ts`); until a read succeeds the policy stays
 * closed, the safe side of this control (the server too answers `allowlist`
 * when it cannot read the setting).
 *
 * The desktop renders this same bundle, so it applies the same policy.
 */
import { useMemo, type ReactNode } from 'react';

import { useGetPlatformSettings } from '@/shared/api/generated/admin/admin';
import type { PlatformSettings } from '@/shared/api/generated/model';
import { getConfig } from '@/shared/config';
import { closedImagePolicy, imagePolicyFromSettings } from '@/shared/ui/lib/imagePolicy';
import { ImagePolicyProvider } from '@/shared/ui/lib/imagePolicyContext';

export interface ImagePolicyBoundaryProps {
  /** Whether a session exists: the settings route needs one. */
  readonly enabled: boolean;
  readonly children: ReactNode;
}

/** The page's origin, then the API's when it is another one (a relative API URL resolves to the page). */
export function deploymentOrigins(pageOrigin: string, serverUrl: string | undefined): readonly string[] {
  const origins = [pageOrigin];
  if (serverUrl === undefined) return origins;
  try {
    const api = new URL(serverUrl, pageOrigin).origin;
    if (api !== 'null' && !origins.includes(api)) origins.push(api);
  } catch {
    // An API URL that does not parse adds no origin.
  }
  return origins;
}

function serverUrl(): string | undefined {
  const config = getConfig();
  return config.status === 'ok' ? config.config.vite_server_url : undefined;
}

export function ImagePolicyBoundary({ enabled, children }: ImagePolicyBoundaryProps): ReactNode {
  const query = useGetPlatformSettings({ query: { enabled } });
  // `.data.data`'s declared type includes the error envelope, which `eliteaFetch` throws instead of resolving.
  const settings = enabled ? (query.data?.data as PlatformSettings | undefined) : undefined;
  const mode = settings?.markdown_image_mode;
  const hosts = settings?.markdown_image_hosts;
  const loaded = settings !== undefined;
  const policy = useMemo(() => {
    const origins = deploymentOrigins(window.location.origin, serverUrl());
    return loaded ? imagePolicyFromSettings(mode, hosts, origins) : closedImagePolicy(origins);
  }, [loaded, mode, hosts]);
  return <ImagePolicyProvider value={policy}>{children}</ImagePolicyProvider>;
}
