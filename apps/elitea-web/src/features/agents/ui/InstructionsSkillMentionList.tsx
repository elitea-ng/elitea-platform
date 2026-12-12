import type { ReactNode } from 'react';
import { useEffect, useRef } from 'react';

import Box from '@mui/material/Box';
import ClickAwayListener from '@mui/material/ClickAwayListener';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { MentionToolItem } from '@/shared/ui/MentionToolItem';

import { MentionPhase, type MentionPhaseValue } from '../lib/constants/mention.constants';
import type { FilteredSkillMentionItem } from '../lib/hooks/useInstructionsSkillMention.hooks';

/** Presentational "~" skill-mention dropdown — ported inline from the baseline's `features/skill/ui/MentionSkillList.jsx` (moved out of `InstructionsInput.tsx` for its 400-line budget, issue 3577). Structurally identical to `InstructionsSlashSuggestionList`'s own "items" branch, minus the tools drill-down phase skills don't have. */
export interface InstructionsSkillMentionListProps {
  readonly phase: MentionPhaseValue;
  readonly filteredItems: readonly FilteredSkillMentionItem[];
  readonly highlightedIndex: number;
  readonly onSelectItem: (item: FilteredSkillMentionItem) => void;
  readonly onClose: () => void;
}

export function InstructionsSkillMentionList({
  phase,
  filteredItems,
  highlightedIndex,
  onSelectItem,
  onClose,
}: InstructionsSkillMentionListProps): ReactNode {
  const containerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!containerRef.current || highlightedIndex < 0) return;
    const container = containerRef.current;
    const highlighted = container.querySelector('[data-highlighted="true"]');
    if (!highlighted) return;
    const stickyHeader = container.firstElementChild;
    const headerHeight = stickyHeader instanceof HTMLElement ? stickyHeader.offsetHeight : 0;
    const containerRect = container.getBoundingClientRect();
    const itemRect = highlighted.getBoundingClientRect();
    const itemTopRelative = itemRect.top - containerRect.top;
    const itemBottomRelative = itemRect.bottom - containerRect.top;
    if (itemTopRelative < headerHeight) {
      container.scrollTop += itemTopRelative - headerHeight;
    } else if (itemBottomRelative > container.clientHeight) {
      container.scrollTop += itemBottomRelative - container.clientHeight;
    }
  }, [highlightedIndex]);

  if (phase === MentionPhase.Idle) return null;

  return (
    <ClickAwayListener onClickAway={onClose}>
      <Box
        ref={containerRef}
        sx={skillListContainerSx}
      >
        <Box sx={skillListHeaderSx}>
          <Typography
            variant="subtitle"
            color="text.primary"
          >
            {t('features.agents.instructionsSkillMentionList.header', 'Mention skill')}
          </Typography>
        </Box>
        {filteredItems.length === 0 ? (
          <Box sx={skillListEmptySx}>
            <Typography
              variant="bodySmall"
              color="text.secondary"
            >
              {t('features.agents.instructionsSkillMentionList.empty', 'No skills attached to this agent')}
            </Typography>
          </Box>
        ) : (
          filteredItems.map((item, index) => (
            <MentionToolItem
              key={item.name}
              label={item.name}
              {...(item.description !== undefined ? { description: item.description } : {})}
              onClick={() => onSelectItem(item)}
              isHighlighted={index === highlightedIndex}
            />
          ))
        )}
      </Box>
    </ClickAwayListener>
  );
}

const skillListContainerSx: SxProps<Theme> = (theme: Theme) => ({
  border: `1px solid ${theme.vars.palette.border.lines}`,
  width: '100%',
  maxWidth: '100%',
  maxHeight: '15.4375rem',
  borderRadius: theme.vars.shape.radiusLg,
  boxSizing: 'border-box',
  padding: '0.75rem',
  display: 'flex',
  flexDirection: 'column',
  gap: '0.5rem',
  background: theme.vars.palette.background.secondary,
  overflowY: 'auto',
});

const skillListHeaderSx: SxProps<Theme> = {
  position: 'sticky',
  top: '-0.75rem',
  zIndex: 1,
  height: '1rem',
  display: 'flex',
  alignItems: 'center',
  padding: '1rem 0.75rem',
  margin: '-0.75rem -0.75rem 0',
  background: 'inherit',
};

const skillListEmptySx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'center',
  padding: '0.5rem 0.75rem',
};
