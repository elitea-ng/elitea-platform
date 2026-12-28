/**
 * "Back up this project" (issue 3920): the categories, the passphrase and the
 * start. Definitions and skill files are always in; the rest is chosen here. A
 * category the platform does not allow is shown disabled, with the reason.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import Typography from '@mui/material/Typography';

import type { BackupCategoryId, ProjectBackupOptionsOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import { CATEGORY_ORDER, unavailableText } from '../model/categories';
import { isChoosable, useCreateBackupForm, type CreateBackupForm } from '../model/useCreateBackupForm';
import { CategoryChoice, type CategoryRow } from './CategoryChoice';
import { FaultNotice } from './FaultNotice';
import { LeftOutLink } from './LeftOutLink';
import { PassphraseFields } from './PassphraseFields';

export interface CreateBackupDialogProps {
  readonly open: boolean;
  readonly onClose: () => void;
  /** The options load; undefined while they do. */
  readonly options: ProjectBackupOptionsOutput | undefined;
  readonly optionsError: unknown;
  readonly onSubmit: (request: ReturnType<CreateBackupForm['request']>) => void;
  readonly submitting: boolean;
  /** The refusal of the last start, shown inside the dialog. */
  readonly submitError: unknown;
  /** The console page with the two switches of what backups may hold (the section `project_backups`); absent for everyone but an administrator of the platform. */
  readonly settingsHref?: string | undefined;
}

function chatsRow(options: ProjectBackupOptionsOutput, settingsHref: string | undefined): Pick<CategoryRow, 'note' | 'link'> {
  if (options.private_chats_of_all_members_allowed === true) {
    return { note: t('projectBackup.chats.allowedOthers', 'The platform also allows the chats of other members and their private chats. They are held in the file.') };
  }
  const note = t(
    'projectBackup.chats.onlyOwn',
    'Your own chats and the shared chats you can read. The chats of other members and their private chats are held only when an administrator of the platform allows it.',
  );
  return settingsHref === undefined
    ? { note }
    : { note, link: { href: settingsHref, text: t('projectBackup.chats.openSettings', 'Open the backup settings') } };
}

function rowsOf(options: ProjectBackupOptionsOutput, form: CreateBackupForm, settingsHref: string | undefined): CategoryRow[] {
  return CATEGORY_ORDER.flatMap((category) => {
    const option = options.categories.find((entry) => entry.category === category);
    if (option === undefined) return [];
    const choosable = isChoosable(option);
    const always = category === 'definitions';
    return [
      {
        category,
        checked: always || (choosable && form.selected.has(category)),
        disabled: always || !choosable,
        note: choosable ? undefined : unavailableText(option.unavailable_reason),
        ...(choosable && category === CHATS ? chatsRow(options, settingsHref) : {}),
      },
    ];
  });
}

/** The body is its own component so the form state starts from the options once they are there. */
function CreateBackupBody({
  options,
  form,
  submitError,
  settingsHref,
}: {
  readonly options: ProjectBackupOptionsOutput;
  readonly form: CreateBackupForm;
  readonly submitError: unknown;
  readonly settingsHref: string | undefined;
}): ReactNode {
  return (
    <Box sx={columnSx}>
      <Typography variant="bodyMedium">
        {t(
          'projectBackup.create.intro',
          'The backup is kept on the server for {{days}} days. You can download it, restore it into a new project or into this one, or delete it. It never holds access tokens, sessions or audit records.',
          { days: options.limits.keep_days },
        )}
      </Typography>
      <LeftOutLink />
      <CategoryChoice
        rows={rowsOf(options, form, settingsHref)}
        onToggle={form.toggle}
        label={t('projectBackup.create.categories', 'What the backup holds')}
      />
      <PassphraseFields
        passphrase={form.passphrase}
        onPassphrase={form.setPassphrase}
        confirmation={form.confirmation}
        onConfirmation={form.setConfirmation}
        minLength={options.passphrase.min_length}
        required={form.passphraseRequired}
        recommended={form.passphraseRecommended}
        problem={form.problem}
      />
      {submitError === undefined || submitError === null ? null : (
        <FaultNotice error={submitError} fallback={t('projectBackup.create.failed', 'The backup could not be started.')} />
      )}
    </Box>
  );
}

function LoadedCreateBackup(props: CreateBackupDialogProps & { readonly options: ProjectBackupOptionsOutput }): ReactNode {
  const { open, onClose, options, onSubmit, submitting, submitError, settingsHref } = props;
  const form = useCreateBackupForm(options);
  return (
    <BaseModal
      open={open}
      onClose={onClose}
      title={t('projectBackup.create.title', 'Back up this project')}
      content={<CreateBackupBody options={options} form={form} submitError={submitError} settingsHref={settingsHref} />}
      onConfirm={() => onSubmit(form.request())}
      actions={{
        confirmText: t('projectBackup.create.start', 'Start backup'),
        confirming: submitting,
        confirmDisabled: !form.canSubmit,
      }}
      data-testid="backup-create-dialog"
    />
  );
}

export function CreateBackupDialog(props: CreateBackupDialogProps): ReactNode {
  const { open, onClose, options, optionsError } = props;
  if (options !== undefined) return <LoadedCreateBackup {...props} options={options} />;
  return (
    <BaseModal
      open={open}
      onClose={onClose}
      title={t('projectBackup.create.title', 'Back up this project')}
      content={
        optionsError === undefined || optionsError === null ? (
          <Box component="output" sx={centerSx} data-testid="backup-create-loading">
            <CircularProgress size={24} aria-label={t('projectBackup.loading', 'Loading')} />
          </Box>
        ) : (
          <FaultNotice error={optionsError} fallback={t('projectBackup.options.failed', 'The options of a backup could not be loaded.')} />
        )
      }
      data-testid="backup-create-dialog"
    />
  );
}

const CHATS: BackupCategoryId = 'chats';
const columnSx = { display: 'flex', flexDirection: 'column', gap: 2 } as const;
const centerSx = { display: 'flex', justifyContent: 'center', padding: 3 } as const;
