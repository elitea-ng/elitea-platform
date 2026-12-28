/**
 * Console › Security signals › Rules (ADR-0058 decisions 5 and 9, E5.13c,
 * issue 2675), at `/security/signals/rules`: the correlation rules with their
 * state, and a drawer per rule with the editor and Reset to default. Rules
 * are defined in code: none can be added or deleted here.
 *
 * Who may change a rule is the capability document's
 * `security_signals_manage` action (`rulesWritable`); a reader of
 * `security.signals.view` alone sees the table and the drawer read-only.
 * The sections later stories add (routes, dry run, responses) mount through
 * `./securityRulesSections`.
 *
 * A failed read says so with a retry, never as "no rules".
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { useAdminConsole } from './api/adminConsoleApi';
import { useSecuritySignalRules } from './api/securitySignalRulesApi';
import { SecurityPanel } from './SecurityPanel';
import { SecurityRuleDrawer } from './SecurityRuleDrawer';
import { rulesWritable } from './securityRulesModel';
import { RULES_TAB_SECTIONS } from './securityRulesSections';
import { SecurityRulesTable } from './SecurityRulesTable';

function LoadFailure({ onRetry }: { readonly onRetry: () => void }): ReactNode {
  return (
    <Alert
      severity="error"
      data-testid="security-rules-error"
      action={
        <Button color="inherit" size="small" onClick={onRetry}>
          {t('pages.admin.securitySignals.retry', 'Retry')}
        </Button>
      }
    >
      {t('pages.admin.securityRules.error', 'The detection rules could not be read.')}
    </Alert>
  );
}

export function AdminSecurityRules(): ReactNode {
  const list = useSecuritySignalRules();
  const writable = rulesWritable(useAdminConsole());
  const [openId, setOpenId] = useState<string | null>(null);
  const open = list.data?.find((rule) => rule.rule_id === openId) ?? null;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, minHeight: 0 }} data-testid="security-rules" data-writable={String(writable)}>
      <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }}>
        {t(
          'pages.admin.securityRules.intro',
          'Each rule watches the raw signals and raises a derived signal when a pattern repeats. Rules ship with the platform: you can tune one or turn it off, never delete it. Every change is audited.',
        )}
      </Typography>
      {list.isPending ? <LinearProgress data-testid="security-rules-loading" /> : null}
      {list.isError ? <LoadFailure onRetry={() => void list.refetch()} /> : null}
      {list.data === undefined ? null : <SecurityRulesTable rules={list.data} onOpen={setOpenId} />}
      {RULES_TAB_SECTIONS.map((section) => (
        <SecurityPanel key={section.key} title={section.title()} testId={`security-rules-section-${section.key}`}>
          {section.render(writable)}
        </SecurityPanel>
      ))}
      <SecurityRuleDrawer rule={open} writable={writable} onClose={() => setOpenId(null)} />
    </Box>
  );
}
