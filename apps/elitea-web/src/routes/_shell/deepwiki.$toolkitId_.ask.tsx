/**
 * DWIKI-031/032 `/deepwiki/$toolkitId/ask` -> the wiki chat at full height (issue
 * 3990; the owner's decision: its own route).
 *
 * NOT NESTED under `/deepwiki/$toolkitId` (the `_` suffix): it is a page of
 * its own, not an outlet inside the reader. `?conversation=<id>` is the
 * session on screen, so a reload resumes it and Back returns to the one
 * before.
 */
import { createFileRoute } from '@tanstack/react-router';

import { hasBackendCapability } from '@/shared/config/backendCapabilities';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { RouteError, RoutePending } from '../-ui/RouteStatus';
import { pickParams } from '../-search/params';
import { DeepWikiAsk } from '@/pages/deepwiki/DeepWikiAsk';
import { useWikiChatPageRoute } from '@/pages/deepwiki/useWikiChatRoute';

export const Route = createFileRoute('/_shell/deepwiki/$toolkitId_/ask')({
  validateSearch: pickParams('conversation', 'page'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: DeepWikiAskRoute,
});

function DeepWikiAskRoute(): React.JSX.Element | null {
  const { toolkitId } = Route.useParams();
  const projectId = useSelectedProjectStore((state) => state.project?.id ?? '');
  const route = useWikiChatPageRoute(toolkitId);

  if (!hasBackendCapability('deepwiki')) return null;
  return <DeepWikiAsk projectId={projectId} toolkitId={toolkitId} {...route} />;
}
