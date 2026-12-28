/** Where a restore goes: into a new project, or into this one (issue 3920). Each way the server does not allow is disabled with its reason. */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { restoreTargetNameMax, type RestorePreviewOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import type { RestoreMode } from '../model/useRestoreFlow';

export interface RestoreTargetChoiceProps {
  readonly targets: RestorePreviewOutput['targets'];
  readonly mode: RestoreMode;
  readonly onMode: (mode: RestoreMode) => void;
  readonly name: string;
  readonly onName: (name: string) => void;
}

export function RestoreTargetChoice({ targets, mode, onMode, name, onName }: RestoreTargetChoiceProps): ReactNode {
  return (
    <Box sx={columnSx} data-testid="restore-target">
      <Typography variant="labelMedium" component="h3" id="restore-target-heading">
        {t('projectBackup.target.title', 'Where to restore')}
      </Typography>
      <RadioGroup
        aria-labelledby="restore-target-heading"
        value={mode}
        onChange={(event) => onMode(event.target.value === 'this_project' ? 'this_project' : 'new_project')}
      >
        <FormControlLabel
          value="new_project"
          disabled={!targets.new_project_allowed}
          control={<Radio />}
          label={t('projectBackup.target.newProject', 'A new project')}
        />
        {targets.new_project_allowed ? null : (
          <Typography variant="bodySmall" sx={mutedSx} data-testid="restore-target-new-reason">
            {t('projectBackup.target.newProjectNotAllowed', 'You may not create a project in the console.')}
          </Typography>
        )}
        <FormControlLabel
          value="this_project"
          disabled={!targets.this_project_allowed}
          control={<Radio />}
          label={t('projectBackup.target.thisProject', 'This project (objects are added, nothing is replaced)')}
        />
        {targets.this_project_allowed ? null : (
          <Typography variant="bodySmall" sx={mutedSx} data-testid="restore-target-this-reason">
            {t('projectBackup.target.thisProjectNotAllowed', 'You may not restore into this project.')}
          </Typography>
        )}
        {targets.this_project_additive_only === true ? (
          <Typography variant="bodySmall" sx={mutedSx}>
            {t('projectBackup.target.additiveOnly', 'This project is under a legal hold: a restore only adds objects to it.')}
          </Typography>
        ) : null}
      </RadioGroup>
      {mode === 'new_project' ? (
        <TextField
          size="small"
          label={t('projectBackup.target.nameLabel', 'Name of the new project')}
          value={name}
          onChange={(event) => onName(event.target.value)}
          error={name.trim() === ''}
          slotProps={{ htmlInput: { maxLength: restoreTargetNameMax, 'data-testid': 'restore-target-name' } }}
        />
      ) : null}
    </Box>
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 1 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
