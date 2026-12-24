/**
 * The toolkits of an import file that already exist in the project (#4509):
 * for each one the preview says so and asks `Use the existing toolkit` or
 * `Create a new one`, in the same words and look as the skill import's
 * conflict. A check that is still running or failed says so; the import then
 * creates new toolkits, as before.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { createdOnText, ImportConflictNotice, ImportMatchList, type ImportMatchOption } from '@/shared/ui/ImportConflict';

import { mismatchLines } from '../lib/importToolkitCheck';
import type { ExistingToolkitRow, ToolkitImportCheck } from '../model/useToolkitImportCheck';

export interface ImportToolkitChoicesProps {
  readonly check: ToolkitImportCheck;
  readonly testIdPrefix: string;
}

/** The id of the "Create a new one" radio; a match id is the server's, so it never starts with this. */
const NEW_OPTION = '\u0000new';

function optionsOf(row: ExistingToolkitRow): readonly ImportMatchOption[] {
  const several = row.matches.length > 1;
  const existing = row.matches.map((match) => ({
    id: match.id,
    name: t('features.agentLifecycle.import.useExisting', 'Use the existing toolkit'),
    // One match: the notice above says since when. Several: each option does.
    createdAt: several ? match.created_at : undefined,
    disabledReason: match.can_use ? undefined : t('features.agentLifecycle.import.cannotUse', 'You may not use this toolkit.'),
  }));
  return [...existing, { id: NEW_OPTION, name: t('features.agentLifecycle.import.createNew', 'Create a new one') }];
}

function linesOf(row: ExistingToolkitRow, canUseAny: boolean): readonly string[] {
  const selected = row.matches.find((match) => match.id === row.choice.matchId) ?? (row.matches.length === 1 ? row.matches[0] : undefined);
  const lines: string[] = [];
  if (row.matches.length === 1 && selected !== undefined) lines.push(createdOnText(selected.created_at));
  if (!canUseAny) lines.push(t('features.agentLifecycle.import.noUsePermission', 'You may not use it, so a new toolkit is created.'));
  if (canUseAny && selected !== undefined) lines.push(...mismatchLines(selected));
  return lines;
}

function ExistingToolkit({ row, check, testIdPrefix }: { readonly row: ExistingToolkitRow; readonly check: ToolkitImportCheck; readonly testIdPrefix: string }): ReactNode {
  const canUseAny = row.matches.some((match) => match.can_use);
  return (
    <ImportConflictNotice
      title={t('features.agentLifecycle.import.toolkitExists', '"{{name}}" already exists in this project', { name: row.name })}
      lines={linesOf(row, canUseAny)}
      testId={`${testIdPrefix}-import-toolkit-existing`}
    >
      {canUseAny && (
        <ImportMatchList
          legend={t('features.agentLifecycle.import.toolkitChoice', 'What to do with "{{name}}"', { name: row.name })}
          options={optionsOf(row)}
          value={row.choice.useExisting && row.choice.matchId !== undefined ? row.choice.matchId : NEW_OPTION}
          onChange={(id) => (id === NEW_OPTION ? check.setUseExisting(row.key, false) : check.setMatch(row.key, id))}
          testId={`${testIdPrefix}-import-toolkit-choice`}
        />
      )}
    </ImportConflictNotice>
  );
}

export function ImportToolkitChoices({ check, testIdPrefix }: ImportToolkitChoicesProps): ReactNode {
  if (check.status === 'idle') return null;
  if (check.status === 'checking') {
    return (
      <Typography component="output" variant="bodySmall" sx={noteSx} data-testid={`${testIdPrefix}-import-toolkits-checking`}>
        {t('features.agentLifecycle.import.toolkitsChecking', 'Checking whether these toolkits already exist…')}
      </Typography>
    );
  }
  if (check.status === 'failed') {
    return (
      <Typography component="output" variant="bodySmall" sx={noteSx} data-testid={`${testIdPrefix}-import-toolkits-check-failed`}>
        {t('features.agentLifecycle.import.toolkitsCheckFailed', 'We could not check whether these toolkits already exist. New toolkits are created.')}
      </Typography>
    );
  }
  if (check.rows.length === 0) return null;
  return (
    <Box sx={listSx} data-testid={`${testIdPrefix}-import-toolkits`}>
      {check.rows.map((row) => (
        <ExistingToolkit key={row.key} row={row} check={check} testIdPrefix={testIdPrefix} />
      ))}
    </Box>
  );
}

const noteSx: SxProps<Theme> = { color: 'role.textMuted' };
const listSx: SxProps<Theme> = (theme: Theme) => ({ display: 'flex', flexDirection: 'column', gap: theme.spacing(1.5), minWidth: 0 });
