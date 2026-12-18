/**
 * The full-height chat's session list (issue 3990), the column left of the
 * conversation: "New conversation", then this toolkit's stored wiki
 * conversations, newest first, the open one marked. Choosing one puts its id
 * in the URL, which is what resumes it, so Back walks the sessions opened.
 *
 * Deleting stays in the header's sessions menu (`WikiChatSessions`), which
 * asks before it deletes.
 */
import AddIcon from '@mui/icons-material/Add';
import Box from '@mui/material/Box';
import List from '@mui/material/List';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemText from '@mui/material/ListItemText';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { WikiConversationSummary } from '../api/wikiHistoryApi';

const columnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1, minHeight: 0 };
const listSx: SxProps<Theme> = { overflowY: 'auto', minHeight: 0, paddingY: 0 };
const emptySx: SxProps<Theme> = { color: 'role.textMuted', paddingX: 1 };

export interface WikiChatSessionListProps {
  readonly conversations: readonly WikiConversationSummary[];
  readonly currentId: string | undefined;
  readonly onSelect: (conversation: WikiConversationSummary) => void;
  readonly onNew: () => void;
  /** A question is running: switching is refused until it lands. */
  readonly disabled: boolean;
}

export function WikiChatSessionList({
  conversations,
  currentId,
  onSelect,
  onNew,
  disabled,
}: WikiChatSessionListProps): React.JSX.Element {
  const label = t('widgets.deepwiki.chat.sessions', 'Past conversations');
  return (
    <Box component="nav" aria-label={label} sx={columnSx} data-testid="wiki-chat-session-list">
      <BaseBtn
        variant="secondary"
        size="small"
        startIcon={<AddIcon fontSize="small" />}
        disabled={disabled}
        onClick={onNew}
        data-testid="wiki-chat-session-new"
      >
        {t('widgets.deepwiki.chat.newSession', 'New conversation')}
      </BaseBtn>
      {conversations.length === 0 ? (
        <Typography variant="bodySmall" sx={emptySx}>
          {t('widgets.deepwiki.chat.noSessions', 'No saved conversations yet.')}
        </Typography>
      ) : (
        <List dense sx={listSx}>
          {conversations.map((conversation) => (
            <ListItemButton
              key={conversation.id}
              selected={conversation.id === currentId}
              aria-current={conversation.id === currentId ? 'page' : undefined}
              disabled={disabled || conversation.chatKey === undefined}
              onClick={() => {
                onSelect(conversation);
              }}
              data-testid="wiki-chat-session-item"
              data-conversation-id={conversation.id}
            >
              <ListItemText
                primary={conversation.name === '' ? t('widgets.deepwiki.chat.untitled', 'Untitled conversation') : conversation.name}
                slotProps={{ primary: { noWrap: true } }}
              />
            </ListItemButton>
          ))}
        </List>
      )}
    </Box>
  );
}
