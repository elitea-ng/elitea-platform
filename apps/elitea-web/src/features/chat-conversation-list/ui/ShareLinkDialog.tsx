/**
 * "Share by link" — the owner's dialog for publishing a conversation behind a
 * token, seeing the links already on it, and revoking them.
 *
 * # The one-shot token, and what the UI has to do about it
 *
 * The server stores only SHA-256 of the token, so the plaintext link exists in
 * exactly one response: the create call's. There is no way to show it again,
 * and no listing that could. The dialog is therefore built around that fact
 * rather than around it: the freshly created URL is copied to the clipboard
 * immediately AND left on screen with an explicit warning that it will not be
 * shown again, and the "active links" list below carries metadata and a Revoke
 * button with no Copy.
 *
 * The SPA this is ported from does have a Copy on every listed link, because
 * its server hands the token back on every read. That is the divergence, and
 * this is where a user meets it.
 */
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import Select from '@mui/material/Select';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import { useQueryClient } from '@tanstack/react-query';
import { useCallback, useState } from 'react';

import { conversationApi, SHARED_CHAT_LINKS_QUERY_KEY, useCreateShareLinkMutation, shareLinkExpiriesWithin, useRevokeShareLinkMutation, useShareLinkMaxLifetime, useShareLinksQuery, type ShareLinkExpiry, type SharedChatLink } from '@/entities/conversation';
import { unwrapListPage } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';

import { buildSharedConversationUrl, getConversationShareBasename } from '../lib/shareUrl';
import type { ChatId, ProjectId } from '@elitea/client-core/ids';

const EXPIRY_OPTIONS: readonly { readonly value: ShareLinkExpiry; readonly label: string }[] = [
  { value: '1h', label: t('features.chatConversationList.shareLink.expiry.1h', '1 hour') },
  { value: '1d', label: t('features.chatConversationList.shareLink.expiry.1d', '1 day') },
  { value: '7d', label: t('features.chatConversationList.shareLink.expiry.7d', '7 days') },
  { value: '30d', label: t('features.chatConversationList.shareLink.expiry.30d', '30 days') },
  { value: '90d', label: t('features.chatConversationList.shareLink.expiry.90d', '90 days') },
  { value: '1y', label: t('features.chatConversationList.shareLink.expiry.1y', '1 year') },
  { value: 'never', label: t('features.chatConversationList.shareLink.expiry.never', 'Never expires') },
];

/**
 * The dialog offers only the expiries up to the platform's "Longest share-link
 * lifetime", and "Never expires" only when that setting is `never` (issue
 * 3749). The list is a convenience: the server refuses a longer expiry on
 * create whatever this sends.
 */
const MIN_PASSWORD_LENGTH = 8;

/** The picker reads the transcript in one page, as playback does. */
const PICKER_PAGE_SIZE = 100;
const PREVIEW_LENGTH = 80;

type ShareScope = 'all' | 'partial';

/** The two fields of a message group the picker needs; the rest of the wire row is not its concern. */
interface PickableMessage {
  readonly id: string | number;
  readonly content?: string;
}

/** The chosen expiry while the setting allows it, else the longest it allows. */
function effectiveExpiry(chosen: ShareLinkExpiry, offered: readonly ShareLinkExpiry[]): ShareLinkExpiry {
  return offered.includes(chosen) ? chosen : (offered.at(-1) ?? '1d');
}

export interface ShareLinkDialogProps {
  readonly open: boolean;
  readonly projectId: ProjectId;
  readonly conversationId: ChatId;
  readonly conversationName?: string;
  readonly onClose: () => void;
}

/** Keyed by conversation so the scope and picked messages of one chat can never ride along to another. */
export function ShareLinkDialog(props: ShareLinkDialogProps): React.JSX.Element {
  return <ShareLinkDialogBody key={String(props.conversationId)} {...props} />;
}

function ShareLinkDialogBody(props: ShareLinkDialogProps): React.JSX.Element {
  const { open, projectId, conversationId, conversationName, onClose } = props;
  const queryClient = useQueryClient();

  const maxLifetime = useShareLinkMaxLifetime(open);
  const offered = shareLinkExpiriesWithin(maxLifetime);
  const [chosenExpiry, setExpiry] = useState<ShareLinkExpiry>('7d');
  // A choice the setting no longer allows (it loaded after the choice, or was lowered) falls to the longest allowed.
  const expiry = effectiveExpiry(chosenExpiry, offered);
  const [password, setPassword] = useState('');
  const [createdUrl, setCreatedUrl] = useState<string | null>(null);
  const [error, setError] = useState('');
  const [scope, setScope] = useState<ShareScope>('all');
  const [selectedIds, setSelectedIds] = useState<ReadonlySet<number>>(new Set());
  const [revokeCandidate, setRevokeCandidate] = useState<number | null>(null);

  const links = useShareLinksQuery({ projectId, conversationId }, open);
  const create = useCreateShareLinkMutation();
  const revoke = useRevokeShareLinkMutation();

  const passwordValid = password.trim() === '' || password.trim().length >= MIN_PASSWORD_LENGTH;
  // The server refuses a partial share that names nothing, so do not offer the click.
  const scopeValid = scope === 'all' || selectedIds.size > 0;

  const toggleMessage = useCallback((id: number) => {
    setSelectedIds((current) => {
      const next = new Set(current);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }, []);

  const invalidate = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: [SHARED_CHAT_LINKS_QUERY_KEY, String(projectId), String(conversationId)] });
  }, [conversationId, projectId, queryClient]);

  const handleCreate = useCallback(() => {
    setError('');
    create.mutate(
      {
        projectId,
        conversationId,
        expiry,
        scope,
        ...(scope === 'partial' ? { message_group_ids: [...selectedIds] } : {}),
        ...(password.trim() !== '' ? { password: password.trim() } : {}),
      },
      {
        onSuccess: (link) => {
          // The BASENAME is part of the address: this router is mounted at
          // `/app/`, and a link that omitted it 404'd at the edge for its
          // recipient while looking correct to the person who created it.
          const url = buildSharedConversationUrl({
            origin: window.location.origin,
            basename: getConversationShareBasename(),
            token: link.token,
          });
          setCreatedUrl(url);
          setPassword('');
          // Best-effort: a clipboard write can be refused (no permission, no
          // secure context). The URL stays on screen either way, which is what
          // makes a refused write recoverable rather than a lost token.
          void navigator.clipboard?.writeText(url).catch(() => undefined);
          invalidate();
        },
        onError: () => setError(t('features.chatConversationList.shareLink.createFailed', 'Could not create the link. Please try again.')),
      },
    );
  }, [conversationId, create, expiry, invalidate, password, projectId, scope, selectedIds]);

  const handleRevoke = useCallback(
    (linkId: number) => {
      setError('');
      revoke.mutate(
        { projectId, conversationId, linkId },
        {
          onSuccess: invalidate,
          onSettled: () => setRevokeCandidate(null),
          onError: () => setError(t('features.chatConversationList.shareLink.revokeFailed', 'Could not revoke the link. Please try again.')),
        },
      );
    },
    [conversationId, invalidate, projectId, revoke],
  );

  const handleClose = useCallback(() => {
    setCreatedUrl(null);
    setPassword('');
    setError('');
    setScope('all');
    setSelectedIds(new Set());
    setRevokeCandidate(null);
    onClose();
  }, [onClose]);

  const content = (
    <Box sx={contentSx} data-testid="share-link-dialog">
      <Typography variant="bodyMedium" component="p" color="text.disabled">
        {t('features.chatConversationList.shareLink.warning', 'Anyone with the link can read this conversation, without signing in. Do not share transcripts that contain sensitive information.')}
      </Typography>

      <Select value={expiry} onChange={(event) => setExpiry(event.target.value)} inputProps={{ 'aria-label': t('features.chatConversationList.shareLink.expiryLabel', 'Link expires after') }} data-testid="share-link-expiry">
        {EXPIRY_OPTIONS.filter((option) => offered.includes(option.value)).map((option) => (
          <MenuItem key={option.value} value={option.value}>
            {option.label}
          </MenuItem>
        ))}
      </Select>

      <RadioGroup
        row
        value={scope}
        onChange={(event) => setScope(event.target.value as ShareScope)}
        aria-label={t('features.chatConversationList.shareLink.scopeLabel', 'Which messages')}
        data-testid="share-link-scope"
      >
        <FormControlLabel value="all" control={<Radio size="small" />} label={t('features.chatConversationList.shareLink.scopeAll', 'All messages')} />
        <FormControlLabel value="partial" control={<Radio size="small" />} label={t('features.chatConversationList.shareLink.scopePartial', 'Selected messages')} />
      </RadioGroup>

      {scope === 'partial' && (
        <MessagePicker projectId={projectId} conversationId={conversationId} selectedIds={selectedIds} onToggle={toggleMessage} />
      )}

      <TextField
        type="password"
        label={t('features.chatConversationList.shareLink.passwordLabel', 'Password (optional, at least 8 characters)')}
        value={password}
        onChange={(event) => setPassword(event.target.value)}
        error={!passwordValid}
        variant="standard"
        fullWidth
        slotProps={{ htmlInput: { 'data-testid': 'share-link-password' } }}
      />

      {error !== '' && (
        <Typography variant="bodyMedium" component="p" color="role.dangerFill" data-testid="share-link-error">
          {error}
        </Typography>
      )}

      {createdUrl !== null && (
        <Box sx={createdSx} data-testid="share-link-created">
          <Typography variant="bodyMedium" component="p" color="role.textMuted" sx={urlSx} data-testid="share-link-created-url">
            {createdUrl}
          </Typography>
          <Typography variant="bodySmall" color="text.disabled">
            {t('features.chatConversationList.shareLink.oneShot', 'Copied to your clipboard. This link is shown once and cannot be retrieved again — if you lose it, revoke it and create a new one.')}
          </Typography>
        </Box>
      )}

      <Typography variant="bodyMedium" component="p" color="role.textMuted">
        {t('features.chatConversationList.shareLink.activeLinks', 'Links on this conversation')}
      </Typography>
      {links.data === undefined || links.data.length === 0 ? (
        <Typography variant="bodySmall" color="text.disabled" data-testid="share-link-empty">
          {t('features.chatConversationList.shareLink.noLinks', 'No links yet.')}
        </Typography>
      ) : (
        links.data.map((link) => <ShareLinkRow key={link.id} link={link} onRevoke={setRevokeCandidate} />)
      )}
    </Box>
  );

  return (
    <>
      <DeleteEntityModal
        open={open && revokeCandidate !== null}
        onClose={() => setRevokeCandidate(null)}
        onConfirm={() => {
          if (revokeCandidate !== null) handleRevoke(revokeCandidate);
        }}
        confirming={revoke.isPending}
        copy={{
          title: t('features.chatConversationList.shareLink.revokeConfirmTitle', 'Revoke link'),
          textContent: t('features.chatConversationList.shareLink.revokeConfirmText', 'Revoke this link? People with the link can no longer open the chat.'),
          confirmText: t('features.chatConversationList.shareLink.revoke', 'Revoke'),
          cancelText: t('features.chatConversationList.shareLink.revokeCancel', 'Cancel'),
        }}
        content={{ inline: '' }}
        data-testid="share-link-revoke-confirm"
      />
      <BaseModal
        open={open}
        onClose={handleClose}
        title={conversationName ?? t('features.chatConversationList.shareLink.title', 'Share by link')}
        content={content}
        actions={{
          node: (
            <>
              <BaseBtn variant="secondary" onClick={handleClose}>
                {t('features.chatConversationList.shareLink.close', 'Close')}
              </BaseBtn>
              <BaseBtn disabled={!passwordValid || !scopeValid || create.isPending} onClick={handleCreate} data-testid="share-link-create">
                {t('features.chatConversationList.shareLink.create', 'Create link')}
              </BaseBtn>
            </>
          ),
        }}
      />
    </>
  );
}

function MessagePicker(props: {
  readonly projectId: ProjectId;
  readonly conversationId: ChatId;
  readonly selectedIds: ReadonlySet<number>;
  readonly onToggle: (id: number) => void;
}): React.JSX.Element {
  const { projectId, conversationId, selectedIds, onToggle } = props;
  const [pageSize, setPageSize] = useState(PICKER_PAGE_SIZE);
  const messages = conversationApi.useMessageList({
    projectId,
    conversationId,
    page: 0,
    pageSize,
    params: { sort_by: 'created_at', sort_order: 'asc' },
  });
  const { rows: pickable, total } = unwrapListPage<PickableMessage>(messages.data, 'conversation.messageList');

  return (
    <Box sx={pickerSx} data-testid="share-link-picker">
      {messages.isError ? (
        <Typography variant="bodySmall" color="role.dangerFill" role="alert">
          {t('features.chatConversationList.shareLink.pickerError', 'Could not load the messages. Close the dialog and try again.')}
        </Typography>
      ) : pickable.length === 0 ? (
        <Typography variant="bodySmall" color="text.disabled">
          {messages.isPending
            ? t('features.chatConversationList.shareLink.pickerLoading', 'Loading messages...')
            : t('features.chatConversationList.shareLink.pickerEmpty', 'This conversation has no messages to share.')}
        </Typography>
      ) : (
        pickable.map((message) => {
          const id = Number(message.id);
          const text = (message.content ?? '').trim();
          return (
            <FormControlLabel
              key={id}
              control={<BaseCheckbox size="small" checked={selectedIds.has(id)} onChange={() => onToggle(id)} />}
              label={text.length > PREVIEW_LENGTH ? `${text.slice(0, PREVIEW_LENGTH)}…` : text || t('features.chatConversationList.shareLink.pickerNoText', '(no text)')}
              data-testid="share-link-picker-item"
            />
          );
        })
      )}
      {total > pickable.length && (
        <BaseBtn variant="secondary" onClick={() => setPageSize((current) => current + PICKER_PAGE_SIZE)} data-testid="share-link-picker-more">
          {t('features.chatConversationList.shareLink.pickerMore', 'Load more messages')}
        </BaseBtn>
      )}
    </Box>
  );
}

function ShareLinkRow(props: { readonly link: SharedChatLink; readonly onRevoke: (linkId: number) => void }): React.JSX.Element {
  const { link, onRevoke } = props;
  return (
    <Box sx={rowSx} data-testid="share-link-row">
      <Box sx={rowMetaSx}>
        <Typography variant="bodySmall" color="role.textMuted">
          {link.active ? t('features.chatConversationList.shareLink.active', 'Active') : t('features.chatConversationList.shareLink.inactive', 'Revoked or expired')}
          {link.has_password ? t('features.chatConversationList.shareLink.protected', ' · Password protected') : ''}
        </Typography>
        <Typography variant="bodySmall" color="text.disabled">
          {t('features.chatConversationList.shareLink.expires', 'Expires ')}
          {link.expires_at === null ? t('features.chatConversationList.shareLink.neverExpires', 'never') : new Date(link.expires_at).toLocaleString()}
          {t('features.chatConversationList.shareLink.views', ' · Opened ')}
          {String(link.access_count)}
        </Typography>
      </Box>
      {link.active && (
        <BaseBtn variant="secondary" onClick={() => onRevoke(link.id)} data-testid="share-link-revoke">
          {t('features.chatConversationList.shareLink.revoke', 'Revoke')}
        </BaseBtn>
      )}
    </Box>
  );
}

const contentSx = { display: 'flex', flexDirection: 'column', gap: '1rem', minWidth: '24rem' } as const;
const pickerSx = { display: 'flex', flexDirection: 'column', maxHeight: '12rem', overflowY: 'auto' } as const;
const createdSx = { display: 'flex', flexDirection: 'column', gap: '0.25rem' } as const;
/**
 * The link, and nothing else, on its own line.
 *
 * `userSelect: 'all'` makes one click select the WHOLE address and only the
 * address. The block it sits in also carries the "shown once" sentence, and
 * the two are adjacent text nodes with no separator between them: a reader
 * who drags across the box, and every reader of `share-link-created`'s
 * `textContent`, gets `…/shared/chat/<token>Copied to your clipboard…` —
 * the token with the next sentence's first word welded onto its end. That is
 * a broken link, and it is broken in the one place this app cannot show
 * again. `share-link-created-url` is therefore the element to read the URL
 * off, and the box around it is only the layout.
 */
const urlSx = { wordBreak: 'break-all', userSelect: 'all' } as const;
const rowSx = { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.5rem' } as const;
const rowMetaSx = { display: 'flex', flexDirection: 'column' } as const;
