/**
 * DWIKI-001 `/deepwiki/$toolkitId` -> the wiki browser for one toolkit.
 *
 * THE TOOLKIT IS IN THE PATH, and the project is not. That split is the legacy
 * addressing rewritten in this app's terms: the vendored bundle took both out
 * of `/app/ui_host/deepwiki/ui/{project}/{toolkit}`, and here the project is
 * whatever the project switcher has selected — the rule every other `_shell`
 * route follows. A project can hold several wiki toolkits pointed at different
 * repositories, so the toolkit is the wiki's address and cannot be inferred.
 */
import { createFileRoute } from '@tanstack/react-router';

import { hasBackendCapability } from '@/shared/config/backendCapabilities';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { RouteError, RoutePending } from '../-ui/RouteStatus';
import { pickParams } from '../-search/params';
import { DeepWikiToolkit } from '@/pages/deepwiki/DeepWikiToolkit';
import { useWikiRouteLink } from '@/pages/deepwiki/useWikiRouteLink';
import { useChatOpenOnLoad, useExpandWikiChat } from '@/pages/deepwiki/useWikiChatRoute';

export const Route = createFileRoute('/_shell/deepwiki/$toolkitId')({
  // `?page=` is the open wiki page; the heading rides in the hash (issue 3984).
  // `?tab=ask` opens the chat docked beside it (issue 3990).
  validateSearch: pickParams('page', 'tab'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: DeepWikiToolkitRoute,
});

function DeepWikiToolkitRoute(): React.JSX.Element | null {
  const { toolkitId } = Route.useParams();
  const projectId = useSelectedProjectStore((state) => state.project?.id ?? '');
  const { link, onLinkChange } = useWikiRouteLink();
  const expandChat = useExpandWikiChat();
  const chatOpenOnLoad = useChatOpenOnLoad();

  if (!hasBackendCapability('deepwiki')) return null;
  return (
    <DeepWikiToolkit
      projectId={projectId}
      toolkitId={toolkitId}
      link={link}
      onLinkChange={onLinkChange}
      onExpandChat={(conversationId) => {
        expandChat(toolkitId, conversationId);
      }}
      chatOpenOnLoad={chatOpenOnLoad}
    />
  );
}
