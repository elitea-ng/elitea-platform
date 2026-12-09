import type { ReactNode } from 'react';

import CloseIcon from '@mui/icons-material/Close';
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import IconButton from '@mui/material/IconButton';
import List from '@mui/material/List';
import ListItem from '@mui/material/ListItem';
import ListItemText from '@mui/material/ListItemText';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

interface DuplicateResolutionDialogProps {
  readonly open: boolean;
  readonly filenames: readonly string[];
  readonly onCancel: () => void;
  readonly onSkip: () => void;
  readonly onReplace: () => void;
  readonly onKeepBoth: () => void;
}

const TITLE_ID = 'artifact-duplicates-title';
const titleRowSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: theme.spacing(1),
});

export function DuplicateResolutionDialog({
  open,
  filenames,
  onCancel,
  onSkip,
  onReplace,
  onKeepBoth,
}: DuplicateResolutionDialogProps): ReactNode {
  // Issue 3382: the title row carries a close (X) button, as the baseline's
  // "Resolve duplicates" dialog does; it cancels like Cancel and Escape. The
  // heading is the title alone (the dialog's accessible name), so the button's
  // "Close" does not join it.
  return (
    <Dialog
      open={open}
      onClose={onCancel}
      aria-labelledby={TITLE_ID}
      fullWidth
      maxWidth="sm"
    >
      <DialogTitle
        component="div"
        // Its own id: without one MUI gives the title row the dialog's
        // `aria-labelledby` id too, duplicating TITLE_ID on the heading.
        id="artifact-duplicates-header"
        sx={titleRowSx}
      >
        <Typography
          id={TITLE_ID}
          variant="headingMedium"
          component="h2"
        >
          {t('artifacts.duplicates.title', 'Files already exist')}
        </Typography>
        <IconButton
          size="small"
          aria-label={t('common.closeAriaLabel', 'Close')}
          onClick={onCancel}
        >
          <CloseIcon fontSize="small" />
        </IconButton>
      </DialogTitle>
      <DialogContent>
        <Typography variant="bodySmall">
          {t('artifacts.duplicates.description', 'Choose how to handle these duplicate files:')}
        </Typography>
        <List dense>
          {filenames.map((filename) => (
            <ListItem key={filename}>
              <ListItemText primary={filename} />
            </ListItem>
          ))}
        </List>
      </DialogContent>
      <DialogActions>
        <Button onClick={onCancel}>{t('common.cancel', 'Cancel')}</Button>
        <Button onClick={onSkip}>{t('artifacts.duplicates.skip', 'Skip duplicates')}</Button>
        <Button onClick={onKeepBoth}>{t('artifacts.duplicates.keepBoth', 'Keep both')}</Button>
        <Button
          color="warning"
          variant="contained"
          onClick={onReplace}
        >
          {t('artifacts.duplicates.replace', 'Replace')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}
