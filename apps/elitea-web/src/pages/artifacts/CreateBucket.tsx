import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useNavigate, useSearch } from '@tanstack/react-router';

import type { Bucket } from '@/entities/bucket';
import {
  daysToRetention,
  retentionMeasureLabel,
  retentionToDays,
  useArtifactBuckets,
  useArtifactMutations,
} from '@/features/artifacts';
import { t } from '@/shared/i18n';
import { RETENTION_MEASURES, type RetentionMeasure } from '@/shared/lib/date';
import { usePageCrumbs } from '@/shared/ui/page-chrome';

import { useSelectedProjectId } from './lib/useSelectedProjectId';

/**
 * The server's own bucket-name rule (`bucketNamePattern` in
 * `internal/api/v2/artifacts/handler.go`): a lowercase letter, then 1-62
 * lowercase letters, digits or hyphens. The length bounds below are the same
 * rule, kept in one place with it. Edit mode never validates the name (the
 * field is read-only and a bucket cannot be renamed), so this applies to
 * create only and never rewrites an existing bucket's name.
 */
const BUCKET_NAME_PATTERN = /^[a-z][a-z0-9-]*$/;
const BUCKET_NAME_MIN_LENGTH = 2;
const BUCKET_NAME_MAX_LENGTH = 63;

function bucketNameRule(): string {
  return t('artifacts.create.nameHelp', 'Start with a letter and use only lowercase letters, numbers, and hyphens.');
}

/** The typed text can never become a valid name, so the form says so at once (#4052). */
function breaksNameRule(name: string): boolean {
  return name !== '' && !BUCKET_NAME_PATTERN.test(name);
}

export function validateBucketName(name: string): string {
  if (name.trim() === '') return 'Name is required.';
  if (breaksNameRule(name)) return bucketNameRule();
  if (name.length < BUCKET_NAME_MIN_LENGTH) return `Name must be at least ${BUCKET_NAME_MIN_LENGTH} characters.`;
  if (name.length > BUCKET_NAME_MAX_LENGTH) return `Name must not exceed ${BUCKET_NAME_MAX_LENGTH} characters.`;
  return '';
}

/**
 * Retention is optional. On create an empty box sends nothing, so the server
 * applies the project's default retention (`resolveCreateRetention`; no
 * default means no expiry). On edit an empty box sends an explicit `null`,
 * which clears the expiry. Only a NON-empty value is validated, and it must be a
 * whole number above zero, in the unit the form shows.
 */
export function validateRetention(raw: string): string {
  const trimmed = raw.trim();
  if (trimmed === '') return '';
  const parsed = Number(trimmed);
  if (!Number.isInteger(parsed)) return 'Retention must be a whole number.';
  if (parsed < 1) return 'Retention must be greater than 0.';
  return '';
}

interface RetentionInput {
  readonly text: string;
  readonly measure: RetentionMeasure;
}

/** An empty box -> `null` (no lifecycle); otherwise the period in days, the unit the server stores. */
export function parseRetentionDays({ text, measure }: RetentionInput): number | null {
  const trimmed = text.trim();
  return trimmed === '' ? null : retentionToDays(Number(trimmed), measure);
}

/** Only the server's own 4xx explanation is shown as written; anything else stays generic. */
function refusalText(cause: unknown, generic: string): string {
  return cause instanceof Error && cause.name === 'ServerRefusal' ? cause.message : generic;
}

/** `?bucket=` -> the bucket being edited, or `undefined` for create mode. */
function editedBucketName(raw: string | undefined): string | undefined {
  return raw !== undefined && raw !== '' ? raw : undefined;
}

/** The form's heading across both modes. */
function formTitle(isEditing: boolean): string {
  return isEditing ? t('artifacts.edit.title', 'Edit bucket') : t('artifacts.create.title', 'New bucket');
}

/** The Name field's helper line. Never empty — see the #138 note at the call site. */
function nameHelperText(isEditing: boolean, showError: boolean, validationError: string): string {
  if (isEditing) return t('artifacts.edit.nameHelp', 'A bucket cannot be renamed after it is created.');
  return showError ? validationError : bucketNameRule();
}

/** The submit button's label across both modes and their pending states. */
function submitLabel(isEditing: boolean, pending: boolean): string {
  if (isEditing) {
    return pending ? t('artifacts.edit.saving', 'Saving…') : t('artifacts.edit.submit', 'Save bucket');
  }
  return pending ? t('artifacts.create.creating', 'Creating…') : t('artifacts.create.submit', 'Create bucket');
}

/**
 * The bucket form, in BOTH its modes.
 *
 * `?bucket=<name>` switches it to edit mode — see this route's own file for
 * why editing arrives on the create path rather than at the baseline's
 * declared-but-never-mounted `/artifacts/edit-bucket`.
 *
 * **Edit does not rename.** The name field is read-only in edit mode
 * because neither API can rename a bucket: `PUT /api/v2/artifacts/buckets/
 * {projectID}/{name}` accepts `retention_days` and `is_pinned` only, and
 * the legacy `editBucket` it replaced merely reconfigured the S3 lifecycle
 * (`expiration_measure`/`expiration_value` -> `configure_bucket_lifecycle`).
 * An editable name box here would be a control that silently discards what
 * the user typed. Retention is therefore the whole of "edit a bucket", and
 * `retention_days` is the field the create path cannot set at all (`POST
 * /buckets` takes `{name}`), which is exactly why the affordance is worth
 * having.
 */
/**
 * The retention box, seeded from the server ONCE — when the bucket row first
 * resolves. Re-seeding on every list refetch would wipe whatever the user had
 * typed since. Its own function so `CreateBucket` stays inside the §3.5
 * cyclomatic-complexity budget.
 */
function useSeededRetention(
  isEditing: boolean,
  bucket: Bucket | undefined,
): [RetentionInput, (value: RetentionInput) => void] {
  const [retention, setRetention] = useState<RetentionInput>({ text: '', measure: 'days' });
  const [seeded, setSeeded] = useState(false);

  useEffect(() => {
    if (!isEditing || seeded || bucket === undefined) return;
    if (bucket.retentionDays !== null) {
      const { value, measure } = daysToRetention(bucket.retentionDays);
      setRetention({ text: String(value), measure });
    }
    setSeeded(true);
  }, [bucket, isEditing, seeded]);

  return [retention, setRetention];
}

/**
 * The retention box. Its own component so `CreateBucket` stays inside the
 * §3.5 cyclomatic-complexity budget — it carries the field's own error/hint
 * branch, which the page does not otherwise need.
 */
function RetentionField(props: {
  value: RetentionInput;
  error: string;
  isEditing: boolean;
  onChange: (value: RetentionInput) => void;
}): ReactNode {
  const { value, error, isEditing, onChange } = props;
  return (
    <Box sx={retentionSx}>
      <TextField
        select
        label={t('artifacts.edit.retentionUnit', 'Retention unit')}
        value={value.measure}
        onChange={(event) => onChange({ ...value, measure: event.target.value as RetentionMeasure })}
      >
        {RETENTION_MEASURES.map((measure) => (
          <MenuItem
            key={measure}
            value={measure}
          >
            {retentionMeasureLabel(measure)}
          </MenuItem>
        ))}
      </TextField>
      <TextField
        label={t('artifacts.edit.retention', 'Retention')}
        value={value.text}
        error={error !== ''}
        helperText={error === '' ? retentionHint(value, isEditing) : error}
        onChange={(event) => onChange({ ...value, text: event.target.value })}
      />
    </Box>
  );
}

/**
 * Says what an empty box means, or how many days a longer unit stands for. The
 * API does not say if the cleanup job runs on this deployment, so the form does
 * not promise that a file is deleted.
 */
function retentionHint(value: RetentionInput, isEditing: boolean): string {
  const days = parseRetentionDays(value);
  if (days !== null && value.measure === 'days') {
    return t('artifacts.edit.retentionCleanup', 'Older files are deleted only if file cleanup is on for this deployment.');
  }
  if (days !== null) {
    return t('artifacts.edit.retentionInDays', '{{days}} days. A month is 30 days and a year is 365 days. Older files are deleted only if file cleanup is on for this deployment.', { days });
  }
  return isEditing
    ? t('artifacts.edit.retentionHelp', 'Leave empty to keep files indefinitely. A change applies to files that are added after it.')
    : t('artifacts.create.retentionDefaultHelp', "Leave empty to use the project's default retention.");
}

export function CreateBucket(): ReactNode {
  const navigate = useNavigate();
  // `strict: false` — this app's convention for reading route search off a
  // page component rather than a route file (see `Artifacts.tsx:58`).
  const search = useSearch({ strict: false }) as { readonly bucket?: string };
  const projectId = useSelectedProjectId();
  const mutations = useArtifactMutations(projectId);

  const editingName = editedBucketName(search.bucket);
  const isEditing = editingName !== undefined;

  // Edit mode has no single-bucket GET wired in this app; the list query is
  // already cached by the page that linked here, so the current retention
  // comes off that row rather than adding a second endpoint.
  const buckets = useArtifactBuckets(isEditing ? projectId : undefined);
  const editedBucket = buckets.data?.find((bucket) => bucket.name === editingName);

  const [name, setName] = useState(editingName ?? 'new-bucket');
  const [retention, setRetention] = useSeededRetention(isEditing, editedBucket);
  const [touched, setTouched] = useState(false);
  const [error, setError] = useState<string>();
  const validationError = isEditing ? '' : validateBucketName(name);
  const showNameError = validationError !== '' && (touched || breaksNameRule(name));
  const retentionError = validateRetention(retention.text);
  usePageCrumbs([{ label: formTitle(isEditing) }]);

  const pending = isEditing ? mutations.editBucketRetention.isPending : mutations.createBucket.isPending;

  const goToBucket = (bucket: string): void => {
    void navigate({ to: '/artifacts', search: { bucket, file: '', folder: '', shared_bucket: '' }, replace: true });
  };

  const submit = (): void => {
    setTouched(true);
    if (validationError !== '' || retentionError !== '' || projectId === undefined) return;
    setError(undefined);
    if (editingName !== undefined) {
      void mutations.editBucketRetention
        .mutateAsync({ name: editingName, retentionDays: parseRetentionDays(retention) })
        .then(() => goToBucket(editingName))
        .catch((cause: unknown) => setError(refusalText(cause, 'Failed to update the bucket.')));
      return;
    }
    void mutations.createBucket
      .mutateAsync({ name: name.trim(), retentionDays: parseRetentionDays(retention) })
      .then(() => goToBucket(name.trim()))
      .catch((cause: unknown) => setError(refusalText(cause, 'Failed to create the bucket.')));
  };

  return (
    <Box sx={rootSx}>
      <Box
        component="form"
        sx={formSx}
        onSubmit={(event) => {
          event.preventDefault();
          submit();
        }}
      >
        {error !== undefined && <Typography role="alert">{error}</Typography>}
        <TextField
          fullWidth
          label={t('common.name', 'Name')}
          value={name}
          slotProps={{ htmlInput: { maxLength: BUCKET_NAME_MAX_LENGTH, readOnly: isEditing } }}
          error={showNameError}
          // The helper line must never collapse. It used to hold the long
          // hint until the field blurred and '' afterwards, so FormHelperText
          // vanished and the button row jumped up 22.9px — and the FIRST
          // click after typing IS that blur, so mousedown landed on the
          // button while mouseup landed 23px below it and no click event was
          // ever generated (#138). Falling back to the hint instead of ''
          // both reserves the line and keeps the naming rule on screen.
          helperText={nameHelperText(isEditing, showNameError, validationError)}
          onBlur={() => setTouched(true)}
          // The server only accepts lowercase names (`^[a-z][a-z0-9-]{1,62}$`); typing
          // `TestBucket` yields `testbucket` instead of a silent 400 (#2002).
          onChange={(event) => setName(event.target.value.toLowerCase())}
        />
        <RetentionField
          value={retention}
          error={retentionError}
          isEditing={isEditing}
          onChange={setRetention}
        />
        <Box sx={{ display: 'flex', gap: 1 }}>
          <Button
            type="submit"
            variant="contained"
            disabled={pending || validationError !== '' || retentionError !== ''}
          >
            {submitLabel(isEditing, pending)}
          </Button>
          <Button onClick={() => void navigate({ to: '/artifacts' })}>{t('common.cancel', 'Cancel')}</Button>
        </Box>
      </Box>
    </Box>
  );
}

const rootSx: SxProps<Theme> = (theme) => ({
  height: '100%',
  display: 'flex',
  justifyContent: 'center',
  padding: theme.spacing(3),
  backgroundColor: theme.vars.palette.background.tabPanel,
});
const formSx: SxProps<Theme> = (theme) => ({
  width: 'min(32rem, 100%)',
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing(2),
});
const retentionSx: SxProps<Theme> = (theme) => ({
  display: 'grid',
  gridTemplateColumns: '1fr 2fr',
  gap: theme.spacing(2),
  alignItems: 'start',
});
