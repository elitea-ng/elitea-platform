/** The facts of a restore preview (issue 3920): what is created, renamed and left out, the clashes, the texts cut out and the warnings. */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { RestorePreviewOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';

import { objectTypeLabel } from '../model/categories';
import { LeftOutLines, leftOutTitle } from './LeftOutLines';
import { LeftOutLink } from './LeftOutLink';
import { BackupNotes } from './BackupNotes';

type ObjectCount = RestorePreviewOutput['objects'][number];

function objectColumns(): GridTableColumn<ObjectCount>[] {
  return [
    { field: 'type', label: t('projectBackup.preview.column.type', 'Type'), width: 'minmax(8rem, 2fr)', render: (row) => objectTypeLabel(row.type) },
    { field: 'create', label: t('projectBackup.preview.column.create', 'Created'), width: '6rem', align: 'right', render: (row) => row.create.toLocaleString() },
    { field: 'rename', label: t('projectBackup.preview.column.rename', 'Renamed'), width: '6rem', align: 'right', render: (row) => row.rename.toLocaleString() },
    { field: 'skip', label: t('projectBackup.preview.column.skip', 'Left out'), width: '6rem', align: 'right', render: (row) => (row.skip ?? 0).toLocaleString() },
  ];
}

/** The counts of objects by type, shared by the preview and the result. */
export function ObjectCounts({ objects, label }: { readonly objects: readonly ObjectCount[]; readonly label: string }): ReactNode {
  return (
    <DataTable
      label={label}
      columns={objectColumns()}
      rows={objects}
      getRowKey={(row) => row.type}
      emptyMessage={t('projectBackup.preview.noObjects', 'No objects.')}
      data-testid="restore-objects"
    />
  );
}

function Block({ title, children, testId }: { readonly title: string; readonly children: ReactNode; readonly testId: string }): ReactNode {
  return (
    <Box component="section" sx={blockSx} data-testid={testId}>
      <Typography variant="labelMedium" component="h3">
        {title}
      </Typography>
      {children}
    </Box>
  );
}

function warningText(code: string): string {
  switch (code) {
    case 'legal_hold_additive_only':
      return t('projectBackup.warning.legalHold', 'This project is under a legal hold, so a restore can only add objects to it.');
    case 'category_not_restorable':
      return t('projectBackup.warning.categoryNotRestorable', 'The file holds a category that this server cannot restore yet. It is left out.');
    default:
      return t('projectBackup.warning.other', 'Notice from the server: {{code}}', { code });
  }
}

export function RestorePreviewFacts({ preview }: { readonly preview: RestorePreviewOutput }): ReactNode {
  const clashes = preview.clashes ?? [];
  const withheld = preview.withheld_text ?? [];
  const warnings = preview.warnings ?? [];
  const leftOut = preview.left_out ?? [];
  return (
    <Box sx={columnSx}>
      {warnings.map((code) => (
        <Alert key={code} severity="warning" data-testid="restore-warning">
          {warningText(code)}
        </Alert>
      ))}
      <Block title={t('projectBackup.preview.objects', 'What the restore makes')} testId="restore-block-objects">
        <ObjectCounts objects={preview.objects} label={t('projectBackup.preview.objectsLabel', 'Objects the restore would make, by type')} />
      </Block>
      <BackupNotes notes={preview.notes} />
      {leftOut.length === 0 ? null : (
        <Block title={leftOutTitle()} testId="restore-block-left-out">
          <LeftOutLines entries={leftOut} />
          <LeftOutLink />
        </Block>
      )}
      {clashes.length === 0 ? null : (
        <Block title={t('projectBackup.preview.clashes', 'Names that are taken and get a new name')} testId="restore-block-clashes">
          <Box component="ul" sx={linesSx}>
            {clashes.map((clash) => (
              <Typography key={`${clash.type}/${clash.name}`} component="li" variant="bodySmall">
                {t('projectBackup.preview.clashLine', '{{name}} becomes {{newName}}', { name: clash.name, newName: clash.new_name })}
              </Typography>
            ))}
          </Box>
        </Block>
      )}
      {withheld.length === 0 ? null : (
        <Block title={t('projectBackup.preview.withheld', 'Texts that were cut out of the file because they looked like a secret')} testId="restore-block-withheld">
          <Box component="ul" sx={linesSx}>
            {withheld.map((entry) => (
              <Typography key={`${entry.object_type}/${entry.object_name}/${entry.field}`} component="li" variant="bodySmall">
                {`${objectTypeLabel(entry.object_type)} ${entry.object_name}: ${entry.field}`}
              </Typography>
            ))}
          </Box>
        </Block>
      )}
    </Box>
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 2 } as const;
const blockSx = { display: 'flex', flexDirection: 'column', gap: 0.5 } as const;
const linesSx = { margin: 0, paddingLeft: 3 } as const;
