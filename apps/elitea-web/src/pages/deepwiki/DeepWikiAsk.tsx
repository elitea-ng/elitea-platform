/**
 * `/deepwiki/$toolkitId/ask` — the wiki chat at full height (issue 3990, the
 * owner's decision: its own route).
 *
 * Resolves the toolkit as the reader's page does (`DeepWikiToolkit`), composes
 * the model picker, and renders the chat page widget. The router stays in the
 * route file: the conversation in the URL and the way back to the reader
 * arrive as props, so this renders in a test without one.
 */
import Box from '@mui/material/Box';

import { useWikiToolkit } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { WikiChatPage } from '@/widgets/deepwiki';

import { RoutePending } from '@/routes/-ui/RouteStatus';

import { useWikiChatModel } from './wikiChatModel';

export interface DeepWikiAskProps {
  readonly projectId: string;
  readonly toolkitId: string;
  /** `?conversation=<id>`, the session on screen. */
  readonly conversationId: string | undefined;
  readonly onConversationChange: (id: string | undefined, options: { readonly replace: boolean }) => void;
  /** Back to the reader with the chat docked. */
  readonly onDock: () => void;
}

export function DeepWikiAsk({
  projectId,
  toolkitId,
  conversationId,
  onConversationChange,
  onDock,
}: DeepWikiAskProps): React.JSX.Element {
  const query = useWikiToolkit(projectId, toolkitId);
  const model = useWikiChatModel(projectId, toolkitId, query.data?.settings);

  if (query.isPending) return <RoutePending />;
  if (query.isError) {
    return (
      <Box data-testid="deepwiki-toolkit-error" sx={{ p: 3 }}>
        <BannerMessage
          variant="error"
          message={t('deepwiki.toolkitFailed', 'This wiki toolkit could not be loaded, so its wikis cannot be listed.')}
        />
      </Box>
    );
  }
  return (
    <WikiChatPage
      // One chat per toolkit: a link to another toolkit's chat keeps this
      // page mounted, and the last toolkit's conversation must not carry over.
      key={`${projectId}:${toolkitId}`}
      projectId={projectId}
      identity={query.data.identity}
      toolkitId={toolkitId}
      settings={query.data.settings}
      conversationId={conversationId}
      onConversationChange={onConversationChange}
      onDock={onDock}
      llmModel={model.llmModel}
      modelPicker={model.modelPicker}
    />
  );
}
