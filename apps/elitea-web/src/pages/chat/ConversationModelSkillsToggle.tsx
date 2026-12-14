/**
 * "Let the model use project skills" (ADR-0050 amendment 3, decision 3), in
 * the conversation's Skills section. On by default. Off means every later turn
 * here gets its pins and picks only, whichever agent or model answers, the
 * Orchestrator included. On does not turn the catalogue on for an agent whose
 * version has "Use project skills" off: the version setting always wins.
 * The server audits each change (decision 8).
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { useConversationModelSkills, useSetConversationModelSkills } from '@/entities/conversation-skill';
import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

export interface ConversationModelSkillsToggleProps {
  readonly projectId: string | undefined;
  readonly conversationId: string;
  /** The caller may not write to the conversation: the setting is shown, not changed. */
  readonly readOnly: boolean;
  /** A refused change, in the person's words. */
  readonly onRefused: (error: unknown) => void;
}

export function ConversationModelSkillsToggle({ projectId, conversationId, readOnly, onRefused }: ConversationModelSkillsToggleProps): ReactNode {
  const read = useConversationModelSkills(projectId, conversationId);
  const set = useSetConversationModelSkills(projectId, conversationId);
  if (read.data === undefined) return null;
  const label = t('chat.skills.modelSkills', 'Let the model use project skills');
  return (
    <Box sx={rowSx} data-testid="conversation-model-skills">
      <Box sx={{ minWidth: 0 }}>
        <Typography variant="labelMedium" component="p" sx={{ margin: 0 }}>
          {label}
        </Typography>
        <Typography variant="labelSmall" component="p" sx={(theme: Theme) => ({ margin: 0, color: theme.vars.palette.role.text })}>
          {t('chat.skills.modelSkillsHint', 'The model can find and load skills it is allowed to read. Off: pinned and picked skills only.')}
        </Typography>
      </Box>
      <BaseSwitch
        checked={read.data}
        disabled={readOnly || set.isPending}
        onChange={(_event, on) => set.mutate(on, { onError: onRefused })}
        aria-label={label}
        data-testid="conversation-model-skills-switch"
      />
    </Box>
  );
}

const rowSx = { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, mb: 0.5 } as const;
