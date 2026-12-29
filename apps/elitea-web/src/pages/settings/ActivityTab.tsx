/**
 * Settings › Analytics › Activity: the project's adoption and cost charts. This
 * was the page `/settings/analytics`; `user_id`, `date_from` and `date_to` still
 * open it on a person and a range (the admin User activity drawer links here).
 */
import { parseObjectId } from '@elitea/client-core/ids';

import { AnalyticsContainer } from '@/features/analytics';
import { useSelectedProjectStore } from '@/widgets/app-shell';

export interface ActivityTabProps {
  readonly userId: string;
  readonly dateFrom: string;
  readonly dateTo: string;
}

/** Both bounds valid and in order, or no range at all. */
function linkedRange(dateFrom: string, dateTo: string): { from: Date; to: Date } | undefined {
  const from = new Date(dateFrom);
  const to = new Date(dateTo);
  if (dateFrom === '' || dateTo === '' || Number.isNaN(from.getTime()) || Number.isNaN(to.getTime())) return undefined;
  return from <= to ? { from, to } : undefined;
}

export function ActivityTab({ userId, dateFrom, dateTo }: ActivityTabProps) {
  const project = useSelectedProjectStore((s) => s.project);
  const initialUserId = parseObjectId(userId) ?? undefined;
  const initialRange = linkedRange(dateFrom, dateTo);
  // Keyed on the link, so following another link to this same route re-opens
  // on that person and range instead of keeping the previous one.
  const key = `${initialUserId ?? ''}|${dateFrom}|${dateTo}`;

  return (
    <AnalyticsContainer
      key={key}
      projectId={project?.id}
      {...(project?.name ? { projectName: project.name } : {})}
      initialUserId={initialUserId}
      initialRange={initialRange}
    />
  );
}
