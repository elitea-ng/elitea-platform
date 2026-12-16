/**
 * A settled answer's swarm children, one folded accordion each with the
 * child's own answer. Split from `ApplicationAnswer.tsx` for its 400-line
 * budget; the markup is unchanged.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { Markdown } from '@/shared/ui/Markdown';

import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { swarmAccordionSlotSx } from './ApplicationAnswer.styles';
import { actionKey, asDraft, swarmChildContent } from './ApplicationAnswerThinking';

export function SwarmChildAnswers({ actions }: { readonly actions: readonly SubAgentGroupable[] }): ReactNode {
  if (actions.length === 0) return null;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, mb: 0.5, width: '100%' }}>
      {actions.map((action, index) => (
        <BasicAccordion
          key={actionKey(action, index)}
          defaultExpanded={false}
          slotSx={swarmAccordionSlotSx}
          items={[
            {
              title: asDraft(action).name || 'Sub-agent',
              content: <Markdown>{swarmChildContent(action)}</Markdown>,
            },
          ]}
        />
      ))}
    </Box>
  );
}
