/**
 * The estimate of a run, shown before the run starts (issue 3889).
 *
 * The numbers are what the engine counted on a clone of the source with its
 * saved scope: the files a run reads, their size, the chunks it sends to the
 * model and the most model calls that makes. No model was called to count
 * them.
 *
 * ABOVE THE THRESHOLD THE RUN IS CONFIRMED EXPLICITLY. The threshold is the
 * deployment's (`ELITEA_INVENTORY_CONFIRM_FILES` and `_CONFIRM_CHUNKS`), and
 * the dialog names the numbers in the confirmation, so a user cannot start a
 * very large run with one click.
 *
 * WITHOUT AN ESTIMATE THE RUN IS NOT CONFIRMED. An engine that answered no
 * numbers is shown as such, and a run started from here does not send the
 * confirmation: the engine then applies its own guard.
 */
import { Fragment, useState } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal';

import { formatBytes, type IngestionEstimate } from '../lib/estimate';
import type { EstimateState } from '../model/useIngestionEstimate';

const mutedSx = { color: 'role.textMuted' } as const;
const numbersSx = { display: 'grid', gridTemplateColumns: '1fr auto', columnGap: 3, rowGap: 1 } as const;

export interface IngestionEstimateDialogProps {
  readonly open: boolean;
  readonly sourceName: string;
  readonly state: EstimateState;
  /** `confirmed` is true when the user saw the numbers and chose to run. */
  readonly onRun: (confirmed: boolean) => void;
  readonly onClose: () => void;
}

function number(value: number): string {
  return value.toLocaleString();
}

function EstimateTable({ estimate }: { readonly estimate: IngestionEstimate }): React.JSX.Element {
  const rows: ReadonlyArray<readonly [string, string, string]> = [
    ['files', t('inventory.estimate.files', 'Files to read'), number(estimate.files)],
    ['selected', t('inventory.estimate.selected', 'Files the scope selects'), number(estimate.filesSelected)],
    ['bytes', t('inventory.estimate.bytes', 'Text to read'), formatBytes(estimate.bytes)],
    ['chunks', t('inventory.estimate.chunks', 'Chunks for the model'), number(estimate.chunks)],
    ['calls', t('inventory.estimate.calls', 'Model calls, at most'), number(estimate.modelCalls)],
  ];
  return (
    <Box sx={numbersSx} data-testid="inventory-estimate-numbers">
      {rows.map(([key, label, value]) => (
        <Fragment key={key}>
          <Typography variant="bodyMedium">{label}</Typography>
          <Typography variant="bodyMedium" data-testid={`inventory-estimate-${key}`}>
            {value}
          </Typography>
        </Fragment>
      ))}
    </Box>
  );
}

function EstimateBody({ state }: { readonly state: EstimateState }): React.JSX.Element {
  if (state.isPending) {
    return (
      <Typography variant="bodyMedium" data-testid="inventory-estimate-pending">
        {t(
          'inventory.estimate.pending',
          'Counting the files this run would read. The source is cloned for this; no model is called.',
        )}
      </Typography>
    );
  }
  if (state.error !== null) {
    return (
      <Box data-testid="inventory-estimate-error">
        <BannerMessage variant="error" message={state.error} />
      </Box>
    );
  }
  if (state.estimate === null) {
    return (
      <Typography variant="bodyMedium" data-testid="inventory-estimate-unavailable">
        {t('inventory.estimate.unavailable', 'This engine gave no estimate: {{text}}', { text: state.text })}
      </Typography>
    );
  }
  return <EstimateTable estimate={state.estimate} />;
}

export function IngestionEstimateDialog({
  open,
  sourceName,
  state,
  onRun,
  onClose,
}: IngestionEstimateDialogProps): React.JSX.Element {
  const [accepted, setAccepted] = useState(false);
  const estimate = state.isPending ? null : state.estimate;
  const mustConfirm = estimate?.confirmationRequired === true;
  const canRun = !state.isPending && state.error === null && (!mustConfirm || accepted);

  return (
    <BaseModal
      open={open}
      title={t('inventory.estimate.title', 'Run ingestion of {{source}}', { source: sourceName })}
      data-testid="inventory-estimate-dialog"
      onClose={onClose}
      content={
        <Stack spacing={2}>
          <EstimateBody state={state} />
          {estimate !== null && mustConfirm ? (
            <>
              <BannerMessage
                variant="warning"
                message={t(
                  'inventory.estimate.above',
                  'This run is above the confirmation threshold of this deployment ({{files}} files or {{chunks}} chunks). Narrow the scope of the source, or confirm the run.',
                  { files: number(estimate.thresholdFiles), chunks: number(estimate.thresholdChunks) },
                )}
              />
              <FormControlLabel
                data-testid="inventory-estimate-accept"
                control={
                  <BaseCheckbox
                    checked={accepted}
                    onChange={(event) => {
                      setAccepted(event.target.checked);
                    }}
                  />
                }
                label={t(
                  'inventory.estimate.accept',
                  'Run it: read {{files}} files and make up to {{calls}} model calls.',
                  { files: number(estimate.files), calls: number(estimate.modelCalls) },
                )}
              />
            </>
          ) : null}
          {estimate === null ? null : (
            <Typography variant="bodySmall" sx={mutedSx}>
              {t(
                'inventory.estimate.note',
                'Unchanged files are not read again. Community labels and embeddings add calls that are not counted here.',
              )}
            </Typography>
          )}
        </Stack>
      }
      actions={{
        node: (
          <>
            <BaseBtn variant="text" size="small" onClick={onClose}>
              {t('inventory.estimate.cancel', 'Cancel')}
            </BaseBtn>
            <BaseBtn
              variant="contained"
              size="small"
              data-testid="inventory-estimate-run"
              disabled={!canRun}
              onClick={() => {
                onRun(estimate !== null);
              }}
            >
              {t('inventory.estimate.run', 'Run ingestion')}
            </BaseBtn>
          </>
        ),
      }}
    />
  );
}
