/**
 * The conversation-list half of the run-history panel (issue #868): one row
 * per past conversation that carried this entity as its
 * `meta.single_participant` — date, a client-derived duration (see
 * `formatRunDuration`'s own doc comment for why it isn't server-computed),
 * the message count `listConversations` already counts, and (#955) the
 * VERSION that produced the run, when the caller can resolve one.
 */
import type { ReactNode } from 'react';

import Button from '@mui/material/Button';
import List from '@mui/material/List';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemText from '@mui/material/ListItemText';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useGetConversation } from '@/shared/api/generated/chat/chat';
import type { ConversationDetail, ConversationSummary, EditorTestRun } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';

import { formatRunDuration } from '../lib/formatRunDuration';
import { formatRunTimestamp } from '../lib/formatRunTimestamp';
import { oneLinePreview, runPreview } from '../lib/runExchange';

export interface RunHistoryListProps {
  /** Needed to read each run's first message (#1981); without it a row shows its title. */
  readonly projectId?: string | undefined;
  readonly rows: readonly ConversationSummary[];
  readonly selectedId: number | undefined;
  readonly onSelect: (row: ConversationSummary) => void;
  readonly onRestoreConversation?: ((conversationId: string) => void) | undefined;
  /**
   * #955 — version id (as a string) -> version name, for the entity this
   * panel is scoped to. Optional: pipelines/toolkits callers that have not
   * threaded their own version list through yet simply get a row with no
   * version name, same as before this issue.
   */
  readonly versionNameById?: ReadonlyMap<string, string> | undefined;
}

const listSx: SxProps<Theme> = { maxHeight: '100%', overflowY: 'auto' };

/**
 * The run's OWN version, off `meta.single_participant.entity_settings.
 * version_id` — the value `AddParticipant` (internal/infra/db/repos/
 * conversations.go) stamps onto the conversation at the moment an
 * agent/pipeline participant joins it. `listConversations` returns `meta`
 * verbatim, so no new endpoint or column is needed to read it back; only a
 * NAME lookup (this entity's own version list) turns the id into the text
 * the case wants.
 */
function versionNameOf(row: ConversationSummary, versionNameById: ReadonlyMap<string, string> | undefined): string | undefined {
  if (versionNameById === undefined) return undefined;
  const singleParticipant = row.meta?.['single_participant'] as Record<string, unknown> | undefined;
  const entitySettings = singleParticipant?.['entity_settings'] as Record<string, unknown> | undefined;
  const versionId = entitySettings?.['version_id'];
  if (typeof versionId !== 'string' && typeof versionId !== 'number') return undefined;
  return versionNameById.get(String(versionId));
}

function secondaryOf(row: ConversationSummary, versionName: string | undefined): string {
  const duration = formatRunDuration(row.created_at, row.updated_at);
  const messages = t('entities.runHistory.list.messageCount', '{{count}} messages', {
    count: row.message_groups_count,
  });
  const parts = [formatRunTimestamp(row.created_at), ...(versionName === undefined ? [] : [versionName]), duration, messages];
  return parts.join(' · ');
}

/** The first two groups are enough to find the first user message; a row must not pull a whole transcript. */
const PREVIEW_GROUPS = 2;

/**
 * A run's headline (#1981): the first thing the user wrote, else the
 * conversation's title. Every run of one agent carries the same title (the
 * agent's name), which told the rows apart not at all. The title is what shows
 * while the message loads, and for good if it cannot be read.
 */
function RunPreview({ projectId, row }: { readonly projectId: string | undefined; readonly row: ConversationSummary }): ReactNode {
  const query = useGetConversation(
    projectId ?? '',
    String(row.id),
    { messages_limit: PREVIEW_GROUPS, sort_order: 'asc' },
    { query: { enabled: projectId !== undefined && projectId !== '', staleTime: 60_000 } },
  );
  const detail = unwrapBody(query.data) as ConversationDetail | undefined;
  return <span data-testid="run-history-preview">{runPreview(detail?.message_groups, row.name)}</span>;
}

export function RunHistoryList({
  projectId,
  rows,
  selectedId,
  onSelect,
  onRestoreConversation,
  versionNameById,
}: RunHistoryListProps): ReactNode {
  return (
    <List dense sx={listSx} data-testid="run-history-list">
      {rows.map((row) => (
        <ListItemButton
          key={row.id}
          selected={row.id === selectedId}
          data-testid="run-history-row"
          data-conversation-id={row.id}
          onClick={() => onSelect(row)}
        >
          <ListItemText
            primary={<RunPreview projectId={projectId} row={row} />}
            secondary={secondaryOf(row, versionNameOf(row, versionNameById))}
            slotProps={{ primary: { noWrap: true }, secondary: { variant: 'bodySmall' } }}
          />
          {onRestoreConversation !== undefined && (
            <Button
              size="small"
              data-testid="run-history-restore-button"
              onClick={(event) => {
                event.stopPropagation();
                onRestoreConversation(String(row.id));
              }}
            >
              <Typography variant="labelSmall">{t('entities.runHistory.list.restore', 'Restore')}</Typography>
            </Button>
          )}
        </ListItemButton>
      ))}
    </List>
  );
}

/** Every row is keyed by its original receipt, not by conversation activity. */
export function editorTestRunKey(run: EditorTestRun): string {
  return `${run.execution_id}:${run.execution_generation}:${run.response_message_id}`;
}

export function EditorTestRunHistoryList({
  rows,
  selectedKey,
  onSelect,
  inputOf,
}: {
  readonly rows: readonly EditorTestRun[];
  readonly selectedKey: string | undefined;
  readonly onSelect: (run: EditorTestRun) => void;
  /** The run's input text when it is known: shown on the row so runs can be told apart (#3786). */
  readonly inputOf?: (run: EditorTestRun) => string | undefined;
}): ReactNode {
  return (
    <List dense sx={listSx} data-testid="editor-test-run-history-list">
      {rows.map((run) => (
        <ListItemButton
          key={editorTestRunKey(run)}
          selected={editorTestRunKey(run) === selectedKey}
          onClick={() => onSelect(run)}
          data-testid="editor-test-run-history-row"
          data-execution-id={run.execution_id}
          data-execution-generation={run.execution_generation}
          data-response-id={run.response_message_id}
        >
          <ListItemText
            primary={run.state}
            secondary={[
              oneLinePreview(inputOf?.(run)),
              run.admitted_at,
              formatRunDuration(run.admitted_at, run.settled_at ?? undefined),
              run.phase,
            ]
              .filter((part) => part !== undefined)
              .join(" · ")}
            slotProps={{ secondary: { variant: "bodySmall" } }}
          />
        </ListItemButton>
      ))}
    </List>
  );
}
