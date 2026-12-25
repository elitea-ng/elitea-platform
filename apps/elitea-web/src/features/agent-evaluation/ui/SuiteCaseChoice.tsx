/**
 * The cases a suite leaves out (issue 4148): one check box per case of a
 * chosen dataset. An unticked case stays in its dataset and in every other
 * run. Cases left out of other datasets are kept as they are.
 */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import type { EvalDataset } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { StatusChip } from '@/shared/ui/status-chip';
import { ShortIds, shortId } from '@/shared/ui/IdText';

import { parseExcluded } from '../lib/suiteOverrides';
import { useEvalDataset } from '../model/useEvalRuns';

interface SuiteCaseChoiceProps {
  readonly projectId: string | undefined;
  readonly datasets: readonly EvalDataset[];
  /** Case numbers separated by commas, as the suite form holds them. */
  readonly excludedCases: string;
  readonly disabled: boolean;
  readonly onExcluded: (next: string) => void;
}

export function SuiteCaseChoice({ projectId, datasets, excludedCases, disabled, onExcluded }: SuiteCaseChoiceProps): ReactNode {
  const [datasetId, setDatasetId] = useState('');
  const dataset = useEvalDataset(projectId, datasetId);
  const excluded = new Set(parseExcluded(excludedCases) ?? []);
  // A case its dataset leaves out of every run is not the suite's to include.
  const cases = datasetId === '' ? [] : (dataset.data?.cases ?? []).filter((entry) => !entry.excluded);
  const active = cases.filter((entry) => !excluded.has(entry.id)).length;
  const toggle = (id: string, include: boolean): void => {
    const next = new Set(excluded);
    if (include) next.delete(id);
    else next.add(id);
    onExcluded([...next].join(', '));
  };
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1, pt: 1 }} data-testid="suite-cases">
      <Box sx={{ display: 'flex', alignItems: 'flex-start', gap: 1 }}>
        <TextField
          select
          size="small"
          fullWidth
          label={t('features.agentEvaluation.suites.casesOf', 'Cases to run, by dataset')}
          value={datasetId}
          helperText={t('features.agentEvaluation.suites.casesHelp', 'A case you untick stays in its dataset and in every other run.')}
          slotProps={{ htmlInput: { 'data-testid': 'suite-cases-dataset' } }}
          onChange={(event) => setDatasetId(event.target.value)}
        >
          {datasets.map((entry) => (
            <MenuItem key={entry.id} value={entry.id}>
              {entry.name}
            </MenuItem>
          ))}
        </TextField>
        {cases.length > 0 && (
          <Box sx={{ flexShrink: 0, pt: 0.5 }} data-testid="suite-cases-active">
            <StatusChip
              variant="chip"
              tone="neutral"
              label={t('features.agentEvaluation.suites.casesActive', '{{active}} / {{total}} active', { active, total: cases.length })}
            />
          </Box>
        )}
      </Box>
      {dataset.isError && (
        <Typography role="alert" variant="bodySmall" color="error">
          {t('features.agentEvaluation.suites.casesError', 'The cases of this dataset could not be loaded.')}
        </Typography>
      )}
      {cases.map((entry) => (
        <FormControlLabel
          key={entry.id}
          data-testid={`suite-case-${entry.id}`}
          control={
            <BaseCheckbox
              checked={!excluded.has(entry.id)}
              disabled={disabled}
              aria-label={t('features.agentEvaluation.suites.includeCase', 'Include case {{id}} in suite', { id: shortId(entry.id) })}
              onChange={(event) => toggle(entry.id, event.target.checked)}
            />
          }
          label={<ShortIds text={t('features.agentEvaluation.suites.caseRow', 'Case {{id}}: {{input}}', { id: entry.id, input: entry.input })} />}
        />
      ))}
      {excluded.size > 0 && (
        <Typography variant="bodySmall" color="role.text" data-testid="suite-cases-left-out">
          <ShortIds text={t('features.agentEvaluation.suites.casesLeftOut', 'Left out: {{cases}}', { cases: [...excluded].join(', ') })} />
        </Typography>
      )}
    </Box>
  );
}
