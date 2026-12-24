/**
 * Editing a source's scope: its branch and the patterns that select its files
 * (issue 3889).
 *
 * The scope is saved into the Inventory toolkit's `source_configs`, which the
 * facade applies to every ingestion of the source — the one this screen
 * starts and the one an agent starts. A pattern is a glob (`*` matches across
 * `/`), and a bare extension (`py`) selects every file with it. An exclude
 * pattern wins over an include pattern.
 *
 * The dialog keeps its own draft. The caller mounts it with a `key` per
 * source, so a dialog opened for another source starts from that source's
 * saved scope and not from the last draft.
 */
import { useId, useState } from 'react';

import FormControlLabel from '@mui/material/FormControlLabel';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import { invalidPatterns, validInterval, type SourceScope } from '../lib/sourceScope';

const hintSx = { color: 'role.textMuted' } as const;

export interface SourceScopeDialogProps {
  readonly open: boolean;
  readonly sourceName: string;
  /** The scope saved now, in the editor's form. */
  readonly initial: SourceScope;
  readonly saving: boolean;
  readonly error: string | null;
  readonly onSave: (scope: SourceScope) => void;
  readonly onClose: () => void;
}

export function SourceScopeDialog({
  open,
  sourceName,
  initial,
  saving,
  error,
  onSave,
  onClose,
}: SourceScopeDialogProps): React.JSX.Element {
  const [draft, setDraft] = useState<SourceScope>(initial);
  const invalid = [...invalidPatterns(draft.include), ...invalidPatterns(draft.exclude)];
  const intervalOk = validInterval(draft.minIntervalMinutes);
  const refreshHintId = useId();

  return (
    <BaseModal
      open={open}
      title={t('inventory.scope.title', 'Scope of {{source}}', { source: sourceName })}
      data-testid="inventory-scope-dialog"
      onClose={onClose}
      content={
        <Stack spacing={2} sx={{ pt: 1 }}>
          <Typography variant="bodySmall" sx={hintSx}>
            {t(
              'inventory.scope.hint',
              'Ingestion reads only the files these patterns select. Write one glob per line: * also matches across folders, and a bare extension such as py selects every .py file. An exclude pattern wins over an include pattern. Leave the include patterns empty to read every supported file.',
            )}
          </Typography>
          <TextField
            label={t('inventory.scope.branch', 'Branch')}
            placeholder={t('inventory.scope.branchPlaceholder', 'The toolkit default branch')}
            value={draft.branch}
            size="small"
            slotProps={{ htmlInput: { 'data-testid': 'inventory-scope-branch' } }}
            onChange={(event) => {
              setDraft({ ...draft, branch: event.target.value });
            }}
          />
          <TextField
            label={t('inventory.scope.include', 'Include patterns')}
            placeholder={t('inventory.scope.includePlaceholder', 'services/gateway/*.go')}
            value={draft.include}
            multiline
            minRows={3}
            slotProps={{ htmlInput: { 'data-testid': 'inventory-scope-include' } }}
            onChange={(event) => {
              setDraft({ ...draft, include: event.target.value });
            }}
          />
          <TextField
            label={t('inventory.scope.exclude', 'Exclude patterns')}
            placeholder={t('inventory.scope.excludePlaceholder', '*_test.go')}
            value={draft.exclude}
            multiline
            minRows={3}
            slotProps={{ htmlInput: { 'data-testid': 'inventory-scope-exclude' } }}
            onChange={(event) => {
              setDraft({ ...draft, exclude: event.target.value });
            }}
          />
          <FormControlLabel
            label={t('inventory.scope.autoRefresh', 'Keep the graph up to date with the branch')}
            control={
              <BaseSwitch
                checked={draft.autoRefresh}
                slotProps={{ input: { 'aria-describedby': refreshHintId } }}
                onChange={(event) => {
                  setDraft({ ...draft, autoRefresh: event.target.checked });
                }}
              />
            }
          />
          <Typography id={refreshHintId} variant="bodySmall" sx={hintSx} data-testid="inventory-scope-refresh-hint">
            {t(
              'inventory.scope.autoRefreshHint',
              'Off by default. When on, the platform checks the branch on GitHub about every five minutes and starts one incremental ingestion when the branch moved. Updates run with the access of the person who switches this on, which is you when you save it: your project role, your permission to run Inventory and your use of the source credential, checked again at every run. If you lose any of them, updates stop and this row says why. A source that was never ingested is not started automatically. Switching it off keeps the minimum interval.',
            )}
          </Typography>
          {draft.autoRefresh ? (
            <TextField
              label={t('inventory.scope.minInterval', 'Minimum minutes between runs')}
              placeholder="60"
              value={draft.minIntervalMinutes}
              size="small"
              error={!intervalOk}
              helperText={
                intervalOk
                  ? t(
                      'inventory.scope.minIntervalHint',
                      'Whole minutes from 15 to 1440. Leave empty for 60. Merges that land meanwhile become one run.',
                    )
                  : t(
                      'inventory.scope.minIntervalInvalid',
                      'Enter a whole number of minutes from 15 to 1440, or leave it empty.',
                    )
              }
              slotProps={{ htmlInput: { 'data-testid': 'inventory-scope-min-interval', inputMode: 'numeric' } }}
              onChange={(event) => {
                setDraft({ ...draft, minIntervalMinutes: event.target.value });
              }}
            />
          ) : null}
          {invalid.length === 0 ? null : (
            <BannerMessage
              variant="error"
              message={t(
                'inventory.scope.comma',
                'A pattern cannot contain a comma: {{patterns}}. Put each pattern on its own line.',
                { patterns: invalid.join(' ') },
              )}
            />
          )}
          {error === null ? null : <BannerMessage variant="error" message={error} />}
        </Stack>
      }
      actions={{
        node: (
          <>
            <BaseBtn variant="text" size="small" onClick={onClose}>
              {t('inventory.scope.cancel', 'Cancel')}
            </BaseBtn>
            <BaseBtn
              variant="contained"
              size="small"
              data-testid="inventory-scope-save"
              disabled={saving || invalid.length > 0 || !intervalOk}
              onClick={() => {
                onSave(draft);
              }}
            >
              {t('inventory.scope.save', 'Save scope')}
            </BaseBtn>
          </>
        ),
      }}
    />
  );
}
