/**
 * One correlation rule's drawer (E5.13c, issue 2675): what it counts, its
 * defaults and the values in effect, and, for a caller who may change rules,
 * the editor. A caller who may only read sees the same values without a
 * control. A rule is never deleted, so there is no delete control.
 *
 * Later stories of the tab add their per-rule sections (the dry run, E5.15
 * issue 2417; the response bindings, E5.14c issue 2677) as rows of
 * `RULE_DRAWER_SECTIONS` (`./securityRulesSections`); each renders under the
 * editor with the rule open.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '@/shared/ui/ResizableDrawer';

import type { SecuritySignalRule } from './api/securitySignalRulesApi';
import { SecurityRuleEditor } from './SecurityRuleEditor';
import { groupKeyLabel } from './securityRulesCopy';
import { RULE_DRAWER_SECTIONS } from './securityRulesSections';
import { windowText } from './securityRulesModel';
import { confidenceLabel, severityLabel } from './securitySignalLabels';

interface Field {
  readonly label: string;
  readonly value: string;
}

function ruleFields(rule: SecuritySignalRule): Field[] {
  const { defaults: d, effective: e } = rule;
  const pair = (now: string, base: string): string =>
    now === base ? now : t('pages.admin.securityRules.drawer.changed', '{{now}} (default {{base}})', { now, base });
  return [
    { label: t('pages.admin.securityRules.column.group', 'Grouped by'), value: groupKeyLabel(rule.group_key) },
    { label: t('pages.admin.securityRules.column.counts', 'Counts'), value: rule.types.join(', ') },
    { label: t('pages.admin.securityRules.column.severity', 'Severity'), value: severityLabel(rule.severity) },
    { label: t('pages.admin.securityRules.column.threshold', 'Threshold'), value: pair(String(e.threshold), String(d.threshold)) },
    { label: t('pages.admin.securityRules.column.window', 'Window'), value: pair(windowText(e.window_seconds), windowText(d.window_seconds)) },
    {
      label: t('pages.admin.securityRules.column.confidence', 'Min. confidence'),
      value: pair(confidenceLabel(e.min_confidence), confidenceLabel(d.min_confidence)),
    },
    {
      label: t('pages.admin.securityRules.column.enabled', 'State'),
      value: e.enabled ? t('pages.admin.securityRules.state.on', 'On') : t('pages.admin.securityRules.state.off', 'Off'),
    },
  ];
}

function Fields({ rule }: { readonly rule: SecuritySignalRule }): ReactNode {
  return (
    <Box component="dl" sx={{ display: 'grid', gridTemplateColumns: 'minmax(8rem, auto) 1fr', columnGap: 2, rowGap: 0.5, m: 0 }}>
      {ruleFields(rule).map((field) => (
        <Box key={field.label} sx={{ display: 'contents' }}>
          <Typography variant="bodySmall" component="dt" sx={{ color: 'role.textMuted' }}>
            {field.label}
          </Typography>
          <Typography variant="bodySmall" component="dd" sx={{ m: 0, overflowWrap: 'anywhere' }}>
            {field.value}
          </Typography>
        </Box>
      ))}
    </Box>
  );
}

export interface SecurityRuleDrawerProps {
  readonly rule: SecuritySignalRule | null;
  /** Whether the editor shows (`rulesWritable`). */
  readonly writable: boolean;
  readonly onClose: () => void;
}

export function SecurityRuleDrawer({ rule, writable, onClose }: SecurityRuleDrawerProps): ReactNode {
  return (
    <ResizableDrawer modal open={rule !== null} onClose={() => onClose()} width={{ xs: '100%', md: '36rem' }}
      aria-label={t('pages.admin.securityRules.drawer.title', 'Detection rule')}>
      {rule === null ? null : (
        <>
          <ResizableDrawerHeader title={rule.title} subtitle={rule.rule_id} onClose={onClose} />
          <ResizableDrawerBody>
            <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="security-rule-drawer" data-rule-id={rule.rule_id}>
              <Fields rule={rule} />
              {rule.notify_only ? (
                <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-rule-notify-only">
                  {t('pages.admin.securityRules.notifyOnly', 'A lead for a person to look at: it notifies and starts no automatic response.')}
                </Typography>
              ) : null}
              {/* Keyed on the rule and its last change, so the form starts from what the server holds. */}
              {writable ? <SecurityRuleEditor key={`${rule.rule_id}:${rule.override?.updated_at ?? ''}`} rule={rule} /> : (
                <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-rule-view-only">
                  {t('pages.admin.securityRules.viewOnly', 'Your roles can read the rules but not change them.')}
                </Typography>
              )}
              {RULE_DRAWER_SECTIONS.map((section) => (
                <Box key={section.key} component="section" data-testid={`security-rule-section-${section.key}`} aria-label={section.title()}
                  sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
                  <Typography variant="headingSmall" component="h3">{section.title()}</Typography>
                  {section.render(rule, writable)}
                </Box>
              ))}
            </Box>
          </ResizableDrawerBody>
        </>
      )}
    </ResizableDrawer>
  );
}
