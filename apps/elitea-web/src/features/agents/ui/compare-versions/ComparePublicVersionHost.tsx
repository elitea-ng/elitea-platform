import type { ReactNode } from 'react';
import { useEffect } from 'react';

import type { AgentPipelineVersionOption } from '../../lib/types';
import { useApplicationsStore } from '../../model/applicationsStore';
import { ComparePublicVersionModal } from './ComparePublicVersionModal';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

/**
 * Mounts the "Compare to public version" modal on the version bar. The ⋮ menu
 * of a fork opens it through the store flag, as it does the version compare
 * modal (#1997); the flag is cleared when the bar goes away, so a modal left
 * open cannot pop up on the next agent.
 */
export interface ComparePublicVersionHostProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId;
  readonly versions: readonly AgentPipelineVersionOption[];
  readonly activeVersionId: VersionId | undefined;
}

export function ComparePublicVersionHost(props: ComparePublicVersionHostProps): ReactNode {
  const open = useApplicationsStore((state) => state.comparePublicOpen);
  const setOpen = useApplicationsStore((state) => state.setComparePublicOpen);
  useEffect(() => () => setOpen(false), [setOpen]);
  if (!open) return null;
  return <ComparePublicVersionModal open onClose={() => setOpen(false)} {...props} />;
}
