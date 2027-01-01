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

export function VersionDiscoverySwitch({ projectId, applicationId, version, disabled }: VersionDiscoverySwitchProps): ReactNode {
  if (projectId === undefined || applicationId === undefined || version === undefined) return null;
  return (
    <ItemDiscoverySwitch
      key={version.id}
      target={{ kind: 'version', projectId, applicationId, versionId: version.id }}
      off={version.discovery_off === true}
      weakDescription={version.discovery_weak_description}
      disabled={disabled}
      published={version.status === 'published'}
    />
  );
}
