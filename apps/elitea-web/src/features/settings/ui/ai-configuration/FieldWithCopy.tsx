/**
 * FieldWithCopy — displays a labeled field with a copy-to-clipboard icon.
 * Used in ProjectAIConfiguration.
 */
import { memo, useCallback } from 'react';

import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import { useTheme } from '@mui/material/styles';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

interface FieldWithCopyProps {
  label: string;
  value: string;
  /** Names the value for a test that has to find it (or mask it: an id is new on every stack). */
  valueTestId?: string;
}

export default memo(function FieldWithCopy({ label, value, valueTestId }: FieldWithCopyProps) {
  const theme = useTheme();
  const handleCopy = useCallback(async () => {
    try {
      await navigator.clipboard.writeText(value);
    } catch {
      // Silently fail
    }
  }, [value]);

  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
      <Typography
        variant="bodySmall"
        color="text.secondary"
        sx={{ flexShrink: 0 }}
      >
        {label}
      </Typography>
      <Typography
        variant="bodySmall"
        color="text.primary"
        {...(valueTestId === undefined ? {} : { 'data-testid': valueTestId })}
        sx={{
          overflow: 'hidden',
          textOverflow: 'ellipsis',
          whiteSpace: 'nowrap',
          flex: 1,
        }}
      >
        {value}
      </Typography>
      <Tooltip title={t('settings.copy', 'Copy')}>
        <IconButton
          size="small"
          onClick={() => void handleCopy()}
        >
          <ContentCopyIcon fontSize="small" sx={{ fontSize: theme.typography.headingMedium.fontSize }} />
        </IconButton>
      </Tooltip>
    </Box>
  );
});
