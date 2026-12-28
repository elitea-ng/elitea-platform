/**
 * What one backup holds, what it left out and why (issue 3920): the counts
 * per category, the types a backup never holds, the texts that looked like a
 * secret and were cut out (named by object and field, never shown), and what a
 * restore will ask the person to connect again.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { ProjectBackupOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { formatDateTime } from '@/shared/ui/grid-table';

import { categoryLabel, leftOutText, objectTypeLabel } from '../model/categories';
import { formatBytes } from '../model/size';
import { BackupNotes } from './BackupNotes';
import { ReconnectListView } from './ReconnectListView';

export interface BackupDetailsDialogProps {
  /** The backup to show; undefined keeps the dialog closed. */
  readonly backup: ProjectBackupOutput | undefined;
  readonly onClose: () => void;
}

function Section({ title, children, testId }: { readonly title: string; readonly children: ReactNode; readonly testId: string }): ReactNode {
  return (
    <Box component="section" sx={sectionSx} data-testid={testId}>
      <Typography variant="labelMedium" component="h3">
        {title}
      </Typography>
      {children}
    </Box>
  );
}

function DetailsBody({ backup }: { readonly backup: ProjectBackupOutput }): ReactNode {
  const excluded = backup.excluded ?? [];
  const withheld = backup.withheld_text ?? [];
  return (
    <Box sx={columnSx}>
      <Typography variant="bodySmall" sx={mutedSx}>
        {backup.size_bytes === undefined || backup.size_bytes === null
          ? t('projectBackup.details.summaryNoSize', 'Made {{date}}.', { date: formatDateTime(backup.created_at) })
          : t('projectBackup.details.summary', 'Made {{date}}. {{size}}.', { date: formatDateTime(backup.created_at), size: formatBytes(backup.size_bytes) })}
      </Typography>
      <Section title={t('projectBackup.details.categories', 'Held in the file')} testId="backup-details-categories">
        <Box component="ul" sx={linesSx}>
          {backup.categories.map((category) => (
            <Typography key={category.category} component="li" variant="bodyMedium">
              {category.included
                ? `${categoryLabel(category.category)}: ${category.count.toLocaleString()}`
                : t('projectBackup.details.notIncluded', '{{name}}: not included', { name: categoryLabel(category.category) })}
              {(category.left_out_count ?? 0) > 0 ? ` ${leftOutText(category.left_out_reason, category.left_out_count ?? 0)}` : ''}
            </Typography>
          ))}
        </Box>
      </Section>
      <BackupNotes notes={backup.notes} />
      {excluded.length === 0 ? null : (
        <Section title={t('projectBackup.details.excluded', 'Never held by a backup')} testId="backup-details-excluded">
          <Box component="ul" sx={linesSx}>
            {excluded.map((entry) => (
              <Typography key={entry.type} component="li" variant="bodySmall">
                {`${objectTypeLabel(entry.type)}: ${entry.count.toLocaleString()}`}
              </Typography>
            ))}
          </Box>
        </Section>
      )}
      {withheld.length === 0 ? null : (
        <Section title={t('projectBackup.details.withheld', 'Texts cut out because they looked like a secret')} testId="backup-details-withheld">
          <Typography variant="bodySmall" sx={mutedSx}>
            {t('projectBackup.details.withheldHint', 'The text is not in the file. Fix it in the original object, then make a new backup.')}
          </Typography>
          <Box component="ul" sx={linesSx}>
            {withheld.map((entry) => (
              <Typography key={`${entry.object_type}/${entry.object_name}/${entry.field}`} component="li" variant="bodySmall">
                {`${objectTypeLabel(entry.object_type)} ${entry.object_name}: ${entry.field}`}
              </Typography>
            ))}
          </Box>
        </Section>
      )}
      <Section title={t('projectBackup.details.reconnect', 'To connect again after a restore')} testId="backup-details-reconnect">
        <ReconnectListView reconnect={backup.reconnect ?? {}} />
      </Section>
    </Box>
  );
}

export function BackupDetailsDialog({ backup, onClose }: BackupDetailsDialogProps): ReactNode {
  return (
    <BaseModal
      open={backup !== undefined}
      onClose={onClose}
      title={t('projectBackup.details.title', 'What this backup holds')}
      content={backup === undefined ? null : <DetailsBody backup={backup} />}
      data-testid="backup-details-dialog"
    />
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 2 } as const;
const sectionSx = { display: 'flex', flexDirection: 'column', gap: 0.5 } as const;
const linesSx = { margin: 0, paddingLeft: 3 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
