/**
 * What an agent's step recorded, under the action of an audit row (ADR-0064
 * section 5): the way in, the client, the tool, the plan (a link to its page, which
 * opens for the plan's own person only) and the approval. A row no agent made
 * renders nothing.
 */
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { AuditSpanRow } from './api/adminAuditApi';
import { agentPlanHref, auditViaLabel } from './auditVia';

type AgentRow = Pick<AuditSpanRow, 'via' | 'mcp_client' | 'tool' | 'plan_id' | 'approval_id' | 'critical_apply'>;

function criticalApplyText(where: string): string {
  return where === 'console'
    ? t('pages.admin.audit.agent.appliedInConsole', 'Critical plan applied in the console')
    : t('pages.admin.audit.agent.appliedInClient', 'Critical plan applied from the client');
}

/** The recorded fields as sentences; an absent one is left out, never shown as empty. */
function agentFacts(row: AgentRow): string[] {
  const facts: string[] = [];
  if (row.mcp_client !== null) {
    facts.push(t('pages.admin.audit.agent.client', 'Client: {{client}}', { client: row.mcp_client }));
  }
  if (row.tool !== null) facts.push(t('pages.admin.audit.agent.tool', 'Tool: {{tool}}', { tool: row.tool }));
  if (row.approval_id !== null) {
    facts.push(t('pages.admin.audit.agent.approval', 'Approval: {{approval}}', { approval: row.approval_id }));
  }
  if (row.critical_apply !== null) facts.push(criticalApplyText(row.critical_apply));
  return facts;
}

export function AuditAgentDetails({ row }: { readonly row: AgentRow }) {
  if (row.via === null) return null;
  return (
    <Box
      data-testid="audit-agent-details"
      sx={{
        display: 'flex',
        alignItems: 'center',
        columnGap: 1,
        rowGap: 0,
        flexWrap: 'wrap',
        overflowWrap: 'anywhere',
        minWidth: '14rem',
      }}
    >
      <Chip size="small" variant="outlined" label={auditViaLabel(row.via)} />
      {agentFacts(row).map((fact) => (
        <Typography key={fact} variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {fact}
        </Typography>
      ))}
      {row.plan_id === null ? null : (
        <Link href={agentPlanHref(row.plan_id)} color="inherit" variant="bodySmall" data-testid="audit-agent-plan">
          {t('pages.admin.audit.agent.plan', 'Plan: {{plan}}', { plan: row.plan_id })}
        </Link>
      )}
    </Box>
  );
}
