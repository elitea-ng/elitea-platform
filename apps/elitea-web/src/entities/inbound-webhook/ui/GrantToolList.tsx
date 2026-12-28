import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';

import type { InboundWebhookGrantCandidate, InboundWebhookGrantCandidates } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { toolKey } from '../model/useGrantForm';
import { categoryText, emptyListText, reasonText, stopsText } from '../model/grantText';

export interface GrantToolListProps {
  readonly candidates: InboundWebhookGrantCandidates;
  readonly selected: ReadonlySet<string>;
  readonly onToggle: (tool: InboundWebhookGrantCandidate) => void;
}

function Targets({ tool }: { readonly tool: InboundWebhookGrantCandidate }): ReactNode {
  if (tool.any_target) {
    return (
      <Typography variant="bodySmall" color="role.warning">
        {t('entities.inboundWebhook.grant.anyTarget', 'No list of allowed targets: it can reach every target its credential reaches.')}
      </Typography>
    );
  }
  if (tool.targets.length === 0) return null;
  return (
    <Typography variant="bodySmall" color="role.textMuted" sx={{ overflowWrap: 'anywhere' }}>
      {t('entities.inboundWebhook.grant.targets', 'Allowed targets: {{targets}}', { targets: tool.targets.join(', ') })}
    </Typography>
  );
}

function ToolRow({ tool, checked, onToggle }: { readonly tool: InboundWebhookGrantCandidate; readonly checked: boolean; readonly onToggle: () => void }): ReactNode {
  const name = `${tool.toolkit_name} / ${tool.tool_name}`;
  const reason = tool.reason === undefined ? undefined : reasonText(tool.reason);
  const id = `inbound-webhook-grant-tool-${toolKey(tool)}`;
  return (
    <Box component="li" sx={{ listStyle: 'none', display: 'flex', flexDirection: 'column', paddingBlock: 1 }} data-testid={id}>
      <FormControlLabel
        control={<BaseCheckbox checked={checked} disabled={!tool.can_be_named} onChange={onToggle} slotProps={{ input: { 'aria-describedby': `${id}-why` } }} />}
        label={`${name} (${categoryText(tool.category)})`}
      />
      <Box id={`${id}-why`} sx={{ paddingInlineStart: 4, display: 'flex', flexDirection: 'column' }}>
        <Typography variant="bodySmall" color="role.textMuted">
          {stopsText(tool.stops_because)}
        </Typography>
        {!tool.can_be_named && reason !== undefined && (
          <Typography variant="bodySmall" color="role.danger" data-testid={`${id}-reason`}>
            {t('entities.inboundWebhook.grant.cannotName', 'Cannot be named: {{reason}}', { reason })}
          </Typography>
        )}
        {tool.can_be_named && <Targets tool={tool} />}
      </Box>
    </Box>
  );
}

/**
 * The tools that would stop an unattended run, each with a box to name it, or
 * the reason it cannot be named. The server judged every one; this list only
 * shows the verdicts. An empty list says why.
 */
export function GrantToolList({ candidates, selected, onToggle }: GrantToolListProps): ReactNode {
  if (candidates.tools.length === 0) {
    return (
      <Typography variant="bodyMedium" data-testid="inbound-webhook-grant-empty">
        {emptyListText(candidates.tier)}
      </Typography>
    );
  }
  return (
    <Box component="ul" sx={{ margin: 0, padding: 0 }} aria-label={t('entities.inboundWebhook.grant.toolsLabel', 'Tools that would stop a run')}>
      {candidates.tools.map((tool) => (
        <ToolRow key={toolKey(tool)} tool={tool} checked={selected.has(toolKey(tool))} onToggle={() => onToggle(tool)} />
      ))}
    </Box>
  );
}
