/**
 * "Previous packages" (ADR-0024 WP9): the branding packages the server kept
 * — the last five applied imports, newest first — each with a Restore that
 * re-applies it exactly as an import would.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import RestoreOutlinedIcon from '@mui/icons-material/RestoreOutlined';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import type { BrandingPackageVersion } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';

import { formatPackageSize, formatPackageTime, shortDigest } from './brandingPackage';

export interface BrandingPackageVersionsProps {
  readonly versions: readonly BrandingPackageVersion[];
  readonly isLoading: boolean;
  readonly error: string | undefined;
  readonly restoringDigest: string | undefined;
  readonly disabled: boolean;
  readonly onRestore: (version: BrandingPackageVersion) => void;
}

function versionColumns({
  restoringDigest,
  disabled,
  onRestore,
}: Omit<BrandingPackageVersionsProps, 'isLoading' | 'error' | 'versions'>): GridTableColumn<BrandingPackageVersion>[] {
  return [
    {
      field: 'product',
      label: t('pages.admin.branding.package.versions.column.product', 'Product'),
      width: 'minmax(8rem, 1fr)',
      render: (version) =>
        version.product === undefined || version.product === ''
          ? t('pages.admin.branding.package.versions.unnamed', 'Unnamed')
          : version.product,
    },
    {
      field: 'exported_at',
      label: t('pages.admin.branding.package.versions.column.exportedAt', 'Exported'),
      width: '11rem',
      hideBelow: 760,
      render: (version) => formatPackageTime(version.exported_at),
    },
    {
      field: 'stored_at',
      label: t('pages.admin.branding.package.versions.column.storedAt', 'Stored'),
      width: '11rem',
      render: (version) => formatPackageTime(version.stored_at),
    },
    {
      field: 'size',
      label: t('pages.admin.branding.package.versions.column.size', 'Size'),
      width: '6rem',
      align: 'right',
      hideBelow: 640,
      render: (version) => formatPackageSize(version.size),
    },
    {
      field: 'digest',
      label: t('pages.admin.branding.package.versions.column.digest', 'Digest'),
      width: '9rem',
      hideBelow: 900,
      render: (version) => <span title={version.digest}>{shortDigest(version.digest)}</span>,
    },
    {
      field: 'actions',
      label: t('pages.admin.branding.package.versions.column.actions', 'Actions'),
      width: '5rem',
      align: 'right',
      render: (version) => (
        <RowActions
          rowName={
            version.product === undefined || version.product === '' ? shortDigest(version.digest) : version.product
          }
          actions={[
            {
              kind: 'custom',
              label:
                restoringDigest === version.digest
                  ? t('pages.admin.branding.package.versions.restoring', 'Restoring…')
                  : t('pages.admin.branding.package.versions.restore', 'Restore'),
              icon: <RestoreOutlinedIcon fontSize="small" />,
              disabled: disabled || restoringDigest !== undefined,
              onClick: () => onRestore(version),
              'data-testid': `branding-package-restore-${shortDigest(version.digest)}`,
            },
          ]}
        />
      ),
    },
  ];
}

function VersionsTable({ versions, ...rest }: Omit<BrandingPackageVersionsProps, 'isLoading' | 'error'>) {
  return (
    <DataTable
      label={t('pages.admin.branding.package.versions.table', 'Kept branding packages')}
      columns={versionColumns(rest)}
      rows={versions}
      getRowKey={(version) => version.digest}
      getRowTestId={(version) => `branding-package-version-${shortDigest(version.digest)}`}
    />
  );
}

export function BrandingPackageVersions(props: BrandingPackageVersionsProps) {
  const { versions, isLoading, error } = props;
  return (
    <Box
      component="section"
      aria-labelledby="branding-package-versions-heading"
      data-testid="branding-package-versions"
      sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }}
    >
      <Typography id="branding-package-versions-heading" variant="headingSmall" component="h2">
        {t('pages.admin.branding.package.versions.title', 'Previous packages')}
      </Typography>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.branding.package.versions.description',
          'Every applied import is kept for rollback; the last five stay. Restore re-applies one exactly as an import would.',
        )}
      </Typography>
      {isLoading ? (
        <LinearProgress aria-label={t('pages.admin.branding.package.versions.loading', 'Loading kept packages')} />
      ) : error !== undefined ? (
        <Alert severity="warning" data-testid="branding-package-versions-error">
          {error}
        </Alert>
      ) : versions.length === 0 ? (
        <Typography variant="bodySmall" color="text.secondary" data-testid="branding-package-versions-empty">
          {t('pages.admin.branding.package.versions.empty', 'No packages have been applied yet.')}
        </Typography>
      ) : (
        <VersionsTable {...props} />
      )}
    </Box>
  );
}
