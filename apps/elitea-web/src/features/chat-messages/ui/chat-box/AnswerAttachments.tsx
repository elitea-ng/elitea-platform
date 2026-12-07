import { useCallback, useMemo, useState, type ReactNode } from 'react';

import { Typography, type Theme } from '@mui/material';

import type { Attachment } from '@/entities/attachment/model/types';
import type { SubAgentGroupable } from '@/entities/message/lib/subAgentGrouping';

import { extractToolArtifactRefs } from '../../lib/toolArtifactRefs';
import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { MessageAttachmentList } from '../attachments/MessageAttachmentList';
import { findAttachmentItems } from './UserMessage.items';

export interface AnswerAttachmentsProps {
  readonly messageItems: ChatMessage['messageItems'];
  readonly toolActions?: readonly SubAgentGroupable[] | undefined;
  readonly isProcessing?: boolean;
  readonly projectId?: string | undefined;
  readonly onOpenFileInCanvas?: ((source: { readonly bucket: string; readonly name: string }) => void) | undefined;
}

/**
 * Resolves displayable attachments for an assistant turn.
 * Prefers persisted `attachment_message` items from `message_items`; only falls
 * back to structured `toolActions` artifact references after the turn settles
 * and before persistence sync replaces them.
 */
export function resolveAnswerAttachments(
  messageItems: ChatMessage['messageItems'],
  toolActions: readonly SubAgentGroupable[] = [],
  isProcessing = false,
): readonly Attachment[] {
  const persisted = findAttachmentItems(messageItems);
  if (persisted.length > 0 || isProcessing) {
    return persisted;
  }

  const seen = new Set<string>();
  const resolved: Attachment[] = [];
  for (const action of toolActions) {
    const record = action as unknown as Readonly<Record<string, unknown>>;
    const rawOutput = [record['toolOutputs'], record['output'], record['content']].find(
      (candidate) => candidate !== undefined && candidate !== null && candidate !== '',
    );
    const refs = extractToolArtifactRefs(
      rawOutput,
      record['toolMeta'] as Readonly<Record<string, unknown>> | undefined,
    );
    for (const ref of refs) {
      if (seen.has(ref.key)) continue;
      seen.add(ref.key);
      resolved.push({
        uuid: ref.key,
        item_type: 'attachment_message',
        name: ref.filePath,
        item_details: {
          name: ref.label,
          filepath: ref.filepath,
          bucket: ref.bucket,
          attachment_type: 'document',
        },
      } as unknown as Attachment);
    }
  }
  return resolved;
}

/**
 * Renders read-only file/image attachments generated on an assistant reply,
 * wiring HTML preview modals and storage downloads without a delete action.
 */
export function AnswerAttachments({
  messageItems,
  toolActions = [],
  isProcessing = false,
  projectId,
  onOpenFileInCanvas,
}: AnswerAttachmentsProps): ReactNode {
  const [attachmentError, setAttachmentError] = useState<string | null>(null);
  const handleError = useCallback((message: string) => {
    setAttachmentError(message);
  }, []);

  const items = useMemo(
    () => resolveAnswerAttachments(messageItems, toolActions, isProcessing),
    [messageItems, toolActions, isProcessing],
  );

  if (items.length === 0 && attachmentError === null) {
    return null;
  }

  return (
    <>
      {items.length > 0 && (
        <MessageAttachmentList
          items={items}
          {...(projectId !== undefined ? { projectId } : {})}
          {...(onOpenFileInCanvas !== undefined ? { onOpenFileInCanvas } : {})}
          onError={handleError}
        />
      )}
      {attachmentError !== null && (
        <Typography
          variant="bodySmall"
          role="alert"
          data-testid="attachment-error"
          sx={(theme: Theme) => ({ mt: 0.5, color: theme.vars.palette.role.danger })}
        >
          {attachmentError}
        </Typography>
      )}
    </>
  );
}
