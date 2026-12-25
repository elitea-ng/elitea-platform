/**
 * The agent, pipeline or skill the builder created or updated in this answer
 * (#3743): a chip with its name and a link that opens its editor, under the
 * answer, so the reply is not the only way to reach what was just made.
 *
 * It reads the answer's own builder calls (`builder_apply`,
 * `create_or_update_skill`): each finished call whose output names an entity
 * is one chip. A refusal or a staged proposal names none, so it has no chip.
 * A reloaded trace step carries no body; like `AnswerRememberedChips`, the
 * body is fetched once through `useTraceStepDetail` when it has a trace-step
 * identity.
 *
 * The link is a plain anchor under the configured app base, not a router
 * link: transcripts also render outside the app router (shared chats, the
 * playback view), as `DelegationNotices` does. Names are untrusted text.
 */
import { useMemo, type MouseEvent, type ReactNode } from 'react';

import SmartToyOutlinedIcon from '@mui/icons-material/SmartToyOutlined';
import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { getConfig } from '@/shared/config';
import { t } from '@/shared/i18n';
import { normalizeBasename } from '@/shared/lib/basename';
import { ToolActionStatus } from '@/shared/lib/chat';
import { ShortIds } from '@/shared/ui/IdText';

import { builderActions, builderEntityOf, builderEntityPath, type BuilderEntity, type BuilderEntityOpener, type BuilderToolAction } from '../../lib/builderResult';
import { useTraceStepDetail } from '../../model/traceStepDetail';

export interface BuilderResultChipsProps {
  readonly toolActions: readonly (BuilderToolAction & { readonly traceStepId?: string; readonly traceMessageGroupId?: string })[] | undefined;
  /** Opens an agent or pipeline in the editor beside the chat. Without it (a shared chat, the playback view), the chip is a plain link. */
  readonly onOpenEntity?: BuilderEntityOpener | undefined;
}

const chipSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  flexWrap: 'wrap',
  alignItems: 'center',
  gap: 1,
  padding: 1,
  paddingInline: 1.5,
  marginBottom: 1.5,
  borderRadius: theme.vars.shape.radiusMd,
  background: theme.vars.palette.background.secondary,
  border: `0.0625rem solid ${theme.vars.palette.border.cardsOutlines}`,
});

function appBase(): string {
  const result = getConfig();
  return import.meta.env.DEV || result.status !== 'ok' ? '' : normalizeBasename(result.config.vite_base_uri);
}

function typeLabel(entity: BuilderEntity): string {
  if (entity.type === 'agent') return t('features.chatMessages.builderChip.agent', 'Agent');
  if (entity.type === 'pipeline') return t('features.chatMessages.builderChip.pipeline', 'Pipeline');
  return t('features.chatMessages.builderChip.skill', 'Skill');
}

function verbLabel(entity: BuilderEntity): string {
  if (entity.op === 'created') return t('features.chatMessages.builderChip.created', 'created');
  if (entity.op === 'updated') return t('features.chatMessages.builderChip.updated', 'updated');
  return '';
}

type ChipAction = NonNullable<BuilderResultChipsProps['toolActions']>[number];

/**
 * One chip per entity: a create followed by updates of the same agent in one
 * answer shows the last call only. Calls whose output is not on the action
 * (a reloaded step, fetched by its chip) cannot be compared and all stay.
 */
function latestPerEntity(actions: readonly ChipAction[]): readonly ChipAction[] {
  const last = new Map<string, number>();
  actions.forEach((action, index) => {
    const entity = builderEntityOf(action.toolOutputs ?? action.content);
    if (entity !== undefined) last.set(`${entity.type}:${String(entity.id)}`, index);
  });
  return actions.filter((action, index) => {
    const entity = builderEntityOf(action.toolOutputs ?? action.content);
    return entity === undefined || last.get(`${entity.type}:${String(entity.id)}`) === index;
  });
}

export function BuilderResultChips({ toolActions, onOpenEntity }: BuilderResultChipsProps): ReactNode {
  const actions = useMemo(() => latestPerEntity(builderActions(toolActions, ToolActionStatus.complete)), [toolActions]);
  if (actions.length === 0) return null;
  return (
    <>
      {actions.map((action, index) => (
        <BuilderResultChip key={typeof action.id === 'string' ? action.id : index} action={action} onOpenEntity={onOpenEntity} />
      ))}
    </>
  );
}

/** A plain click opens the editor beside the chat; a modified click (new tab) and a refused open keep the link. */
function openHandler(entity: BuilderEntity, href: string, onOpenEntity: BuilderEntityOpener | undefined): ((event: MouseEvent<HTMLAnchorElement>) => void) | undefined {
  if (onOpenEntity === undefined || entity.type === 'skill') return undefined;
  return (event) => {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    void onOpenEntity(entity)
      .catch(() => false)
      .then((opened) => {
        if (!opened) window.location.assign(href);
      });
  };
}

function BuilderResultChip({ action, onOpenEntity }: { readonly action: ChipAction; readonly onOpenEntity: BuilderEntityOpener | undefined }): ReactNode {
  const needsFetch = !action.toolOutputs && !action.content && action.traceStepId !== undefined;
  const fetched = useTraceStepDetail(action, needsFetch);
  const entity = builderEntityOf(fetched?.output ?? action.toolOutputs ?? action.content);
  if (entity === undefined) return null;
  const verb = verbLabel(entity);
  const href = `${appBase()}${builderEntityPath(entity)}`;
  const name = entity.name === '' ? `#${String(entity.id)}` : entity.name;
  return (
    <Box sx={chipSx} data-testid={`builder-result-chip-${entity.type}-${String(entity.id)}`}>
      <SmartToyOutlinedIcon fontSize="small" />
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {verb === '' ? typeLabel(entity) : `${typeLabel(entity)} ${verb}`}
      </Typography>
      <Link href={href} onClick={openHandler(entity, href, onOpenEntity)} variant="bodyMedium" data-testid="builder-result-link">
        <ShortIds text={name} />
      </Link>
    </Box>
  );
}
