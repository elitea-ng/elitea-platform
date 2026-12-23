import type { ReactNode } from 'react';

import FormHelperText from '@mui/material/FormHelperText';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import { PublishingTerms } from '@/shared/ui/PublishingTerms';

import { PUBLISH_CATEGORIES, type PublishCategory } from '../lib/publishValidation';

/**
 * Step 1 of the publish wizard: the version name, the category and the terms.
 *
 * Split out of `PublishVersionDialog` because the dialog holds two steps and
 * both of them inline put it over the §3.5 complexity budget. The split is
 * along the seam the wizard already has, so nothing new has to be kept in
 * step between them.
 */
export interface PublishPreparationStepProps {
  readonly versionName: string;
  readonly onVersionNameChange: (next: string) => void;
  readonly nameValid: boolean;
  readonly category: PublishCategory | '';
  readonly onCategoryChange: (next: PublishCategory | '') => void;
  readonly agreed: boolean;
  readonly onAgreedChange: (next: boolean) => void;
  /** Absent for a change request: its summary is the release notes. */
  readonly releaseNotes?: string;
  readonly onReleaseNotesChange?: (next: string) => void;
  /**
   * Set once Continue was pressed with something missing (#2025): the empty
   * fields are then marked instead of the click doing nothing.
   */
  readonly showErrors?: boolean;
}

export function PublishPreparationStep({
  versionName,
  onVersionNameChange,
  nameValid,
  category,
  onCategoryChange,
  agreed,
  onAgreedChange,
  releaseNotes = '',
  onReleaseNotesChange,
  showErrors = false,
}: PublishPreparationStepProps): ReactNode {
  const nameMissing = showErrors && versionName === '';
  const categoryMissing = showErrors && category === '';
  const termsMissing = showErrors && !agreed;
  return (
    <>
      <TextField
        label={t('features.agentLifecycle.publish.versionName', 'Version name')}
        value={versionName}
        onChange={(event) => onVersionNameChange(event.target.value)}
        error={(versionName !== '' && !nameValid) || nameMissing}
        helperText={
          nameMissing
            ? t('features.agentLifecycle.publish.versionNameRequired', 'Enter a version name.')
            : t(
                'features.agentLifecycle.publish.versionNameHelp',
                'Only letters, numbers, dots, hyphens and underscores are allowed.',
              )
        }
        slotProps={{ htmlInput: { 'data-testid': 'publish-version-name' } }}
        fullWidth
      />
      <Select
        displayEmpty
        value={category}
        onChange={(event) => onCategoryChange(event.target.value)}
        data-testid="publish-category"
        error={categoryMissing}
        fullWidth
      >
        <MenuItem value="">{t('features.agentLifecycle.publish.noCategory', 'Category')}</MenuItem>
        {PUBLISH_CATEGORIES.map((name) => (
          <MenuItem key={name} value={name}>
            {name}
          </MenuItem>
        ))}
      </Select>
      {categoryMissing && (
        <FormHelperText error data-testid="publish-category-error">
          {t('features.agentLifecycle.publish.categoryMissing', 'Choose a category.')}
        </FormHelperText>
      )}
      {onReleaseNotesChange !== undefined && (
        <TextField
          label={t('features.agentLifecycle.publish.releaseNotes', 'Release notes (optional)')}
          helperText={t(
            'features.agentLifecycle.publish.releaseNotesHelp',
            'Say what changed. The Marketplace listing shows this text.',
          )}
          value={releaseNotes}
          onChange={(event) => onReleaseNotesChange(event.target.value)}
          multiline
          minRows={3}
          slotProps={{ htmlInput: { maxLength: 4000, 'data-testid': 'publish-release-notes' } }}
          fullWidth
        />
      )}
      <PublishingTerms kind="agent" agreed={agreed} onAgreedChange={onAgreedChange} showError={termsMissing} />
    </>
  );
}
