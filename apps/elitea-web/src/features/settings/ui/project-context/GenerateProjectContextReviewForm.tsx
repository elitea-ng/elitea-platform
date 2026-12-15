/**
 * GenerateProjectContextReviewForm — form displayed inside the generate
 * modal for reviewing and editing the AI-generated context draft.
 * Ported from `apps/elitea-ui/src/[fsd]/features/settings/ui/project-context/GenerateProjectContextReviewForm.jsx`.
 *
 * Styling is provided by shared MUI overrides (MuiOutlinedInput, MuiFormControlLabel,
 * MuiFormHelperText) — no internal selectors or theme.palette reads here.
 */
import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import { memo, useCallback, useEffect } from 'react';

import { t } from '@/shared/i18n';

export interface GenerateProjectContextReviewFormProps {
  draft: { project_background?: string };
  onChange: (draft: { project_background?: string }) => void;
  onValidationChange?: (isValid: boolean) => void;
}

const MAX_CHARS = 2500;

export const GenerateProjectContextReviewForm = memo(function GenerateProjectContextReviewForm({
  draft,
  onChange,
  onValidationChange,
}: GenerateProjectContextReviewFormProps) {
  const projectBackground = draft.project_background || '';

  // The draft is the whole context (refine mode builds on the existing one), so its own length is what counts.
  const effectiveLength = projectBackground.length;
  const charError = effectiveLength > MAX_CHARS;
  const isValid = projectBackground.trim().length > 0 && !charError;

  useEffect(() => {
    onValidationChange?.(isValid);
  }, [isValid, onValidationChange]);

  const handleChange = useCallback(
    (e: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => {
      onChange({ ...draft, project_background: e.target.value });
    },
    [draft, onChange],
  );

  return (
    <Box sx={styles.container}>
      <Box sx={styles.field}>
        <Typography variant="bodyMedium" sx={styles.label}>
          {t('entities.projectContext.reviewForm.projectBackground', 'Project Background')}
        </Typography>
        <TextField
          fullWidth
          size="small"
          multiline
          minRows={8}
          maxRows={16}
          value={projectBackground}
          onChange={handleChange}
          slotProps={{ htmlInput: { maxLength: MAX_CHARS } }}
          helperText={
            charError
              ? t('entities.projectContext.reviewForm.charExceeded', 'Combined content exceeds 2500 characters.')
              : `${effectiveLength}/${MAX_CHARS}`
          }
          error={charError}
        />
      </Box>
    </Box>
  );
});

const styles = {
  container: {
    display: 'flex',
    flexDirection: 'column',
    gap: '1rem',
  },
  field: {
    display: 'flex',
    flexDirection: 'column',
    gap: '0.5rem',
  },
  label: {
    fontWeight: 500,
  },
};
