/**
 * The access review export of the Access page (ADR-0059 R4.3, issue 2549):
 * pick a period and what to save, and download it. Every set as JSON, or one
 * set as CSV: the role holders, the role changes of the period, the tokens
 * with administration access, or the elevations of the period with their
 * review outcome.
 *
 * Shown to a holder of `access.roles.view` or `entitlements.export` (or to
 * everyone when the injected permission list is not the caller's). That is
 * presentation only: the server gates the route and audits every run.
 */
import { useState, type ReactNode } from 'react';

import FactCheckOutlinedIcon from '@mui/icons-material/FactCheckOutlined';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import CircularProgress from '@mui/material/CircularProgress';
import MenuItem from '@mui/material/MenuItem';
import Snackbar from '@mui/material/Snackbar';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { adminUiPermissionsKnown, adminUiShowsControlFor } from './adminUiConfig';
import { ACCESS_REVIEW_SETS, downloadAccessReview, type AccessReviewSet } from './api/adminAccessReportsApi';

/** The names the server's gate accepts. */
const EXPORT_PERMISSIONS = ['access.roles.view', 'admin.auth.users', 'modes.users', 'entitlements.export'];

/** What to download: every set as JSON, or one set as CSV. */
type ExportChoice = 'all' | AccessReviewSet;

/** The choices, in the order the menu lists them. */
const EXPORT_CHOICES: readonly ExportChoice[] = ['all', ...ACCESS_REVIEW_SETS];

function choiceLabel(choice: ExportChoice): string {
  switch (choice) {
    case 'all':
      return t('pages.admin.access.review.all', 'Everything (JSON)');
    case 'role_holders':
      return t('pages.admin.access.review.roleHolders', 'Role holders (CSV)');
    case 'role_history':
      return t('pages.admin.access.review.roleHistory', 'Role changes of the period (CSV)');
    case 'tokens':
      return t('pages.admin.access.review.tokens', 'Tokens with administration access (CSV)');
    case 'elevations':
      return t('pages.admin.access.review.elevations', 'Elevations of the period (CSV)');
  }
}

function showsExport(): boolean {
  return !adminUiPermissionsKnown() || EXPORT_PERMISSIONS.some((name) => adminUiShowsControlFor(name));
}

/** The first day of the month before today, for the default period. */
function defaultFrom(today: Date): string {
  return new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth() - 1, 1)).toISOString().slice(0, 10);
}

export function AccessReviewExport(): ReactNode {
  const [fromDay, setFromDay] = useState(() => defaultFrom(new Date()));
  const [toDay, setToDay] = useState(() => new Date().toISOString().slice(0, 10));
  const [choice, setChoice] = useState<ExportChoice>('all');
  const [exporting, setExporting] = useState(false);
  const [failed, setFailed] = useState(false);
  if (!showsExport()) return null;

  const periodValid = fromDay === '' || toDay === '' || fromDay <= toDay;
  const onExport = (): void => {
    setFailed(false);
    setExporting(true);
    downloadAccessReview(
      choice === 'all' ? { format: 'json', fromDay, toDay } : { format: 'csv', set: choice, fromDay, toDay },
    )
      .catch(() => setFailed(true))
      .finally(() => setExporting(false));
  };

  return (
    <Box component="section" sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="admin-access-review">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.access.review.title', 'Access review export')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.access.review.subtitle',
          'Who holds an administration role and since when, the role changes and elevations of the period, and the tokens with administration access. Every export is recorded in the audit trail.',
        )}
      </Typography>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', alignItems: 'flex-start', gap: 1 }}>
        <TextField
          data-testid="admin-access-review-date"
          label={t('pages.admin.access.review.from', 'From')}
          type="date"
          size="small"
          value={fromDay}
          onChange={(event) => setFromDay(event.target.value)}
          slotProps={{ inputLabel: { shrink: true }, htmlInput: { 'data-testid': 'admin-access-review-from' } }}
        />
        <TextField
          data-testid="admin-access-review-date"
          label={t('pages.admin.access.review.to', 'To (included)')}
          type="date"
          size="small"
          value={toDay}
          onChange={(event) => setToDay(event.target.value)}
          error={!periodValid}
          helperText={periodValid ? undefined : t('pages.admin.access.review.periodInvalid', 'The period ends before it starts.')}
          slotProps={{ inputLabel: { shrink: true }, htmlInput: { 'data-testid': 'admin-access-review-to' } }}
        />
        <TextField
          select
          label={t('pages.admin.access.review.what', 'What')}
          size="small"
          value={choice}
          onChange={(event) => setChoice(event.target.value as ExportChoice)}
          sx={{ minWidth: '16rem' }}
          slotProps={{ htmlInput: { 'data-testid': 'admin-access-review-choice' } }}
        >
          {EXPORT_CHOICES.map((entry) => (
            <MenuItem key={entry} value={entry}>
              {choiceLabel(entry)}
            </MenuItem>
          ))}
        </TextField>
        <Button
          variant="elitea"
          color="tertiary"
          size="small"
          startIcon={exporting ? <CircularProgress size={14} /> : <FactCheckOutlinedIcon fontSize="small" />}
          onClick={onExport}
          disabled={exporting || !periodValid}
          sx={{ whiteSpace: 'nowrap', textTransform: 'none' }}
          data-testid="admin-access-review-download"
        >
          {t('pages.admin.access.review.download', 'Download')}
        </Button>
      </Box>
      <Snackbar
        open={failed}
        autoHideDuration={6000}
        onClose={() => setFailed(false)}
        message={t('pages.admin.access.review.failed', 'The access review could not be exported.')}
        data-testid="admin-access-review-error"
      />
    </Box>
  );
}
