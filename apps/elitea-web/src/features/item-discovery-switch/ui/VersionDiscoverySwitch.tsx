/**
 * The Auto-discovery switch under the description of an agent or pipeline
 * editor (ADR-0080). A version that is not saved yet has no id to write to, so
 * it shows nothing; the switch appears once the version exists.
 */
import type { ReactNode } from 'react';

import type { ApplicationVersionDetail } from '@/shared/api/generated/model';

import { ItemDiscoverySwitch } from './ItemDiscoverySwitch';

export interface VersionDiscoverySwitchProps {
  readonly projectId: string | undefined;
  readonly applicationId: string | undefined;
  readonly version: ApplicationVersionDetail | undefined;
  readonly disabled: boolean;
}

/** The weak-description flag the server sends once it can (#5031); read without a typed field until then. */
function weakDescriptionOf(version: ApplicationVersionDetail): boolean | undefined {
  const flag = (version as Record<string, unknown>)['discovery_weak_description'];
  return typeof flag === 'boolean' ? flag : undefined;
}

export function VersionDiscoverySwitch({ projectId, applicationId, version, disabled }: VersionDiscoverySwitchProps): ReactNode {
  if (projectId === undefined || applicationId === undefined || version === undefined) return null;
  return (
    <ItemDiscoverySwitch
      key={version.id}
      target={{ kind: 'version', projectId, applicationId, versionId: version.id }}
      off={version.discovery_off === true}
      weakDescription={weakDescriptionOf(version)}
      disabled={disabled}
      published={version.status === 'published'}
    />
  );
}
