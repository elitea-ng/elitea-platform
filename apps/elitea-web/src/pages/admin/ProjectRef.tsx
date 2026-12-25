/**
 * A project named by a page that only holds its id: the name when the project
 * list knows it, else the first 8 characters of the id; the full id stays in
 * the tooltip. No project at all is the platform itself.
 */
import type { ReactNode } from 'react';

import { t } from '@/shared/i18n';
import { IdText } from '@/shared/ui/IdText';

import { useProjectNames } from './useProjectNames';

export function ProjectRef({
  projectId,
  named = true,
}: {
  readonly projectId: string | null | undefined;
  /** False in a project view: no admin route is read, the short id is shown. */
  readonly named?: boolean;
}): ReactNode {
  const nameOf = useProjectNames(named);
  if (projectId === null || projectId === undefined || projectId === '') {
    return t('pages.admin.securitySignals.top.platform', 'Platform');
  }
  const name = nameOf(projectId);
  return <IdText id={projectId} name={name} short={name === undefined} data-testid="project-ref" />;
}
