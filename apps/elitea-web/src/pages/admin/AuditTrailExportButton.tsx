/**
 * "Export" on the Audit Trail page (ADR-0058 E5.17, #2419): the rows of the
 * current filters as a CSV or JSON file, up to 100 000 rows.
 *
 * Rendered only for a caller whose capability document holds the
 * `audit_trail_view` action (presentation only: the route is gated
 * server-side on `models.admin.audit_trail.view`, and every export writes an
 * audit row before any data is sent).
 */
import { useState } from 'react';

import FileDownloadOutlinedIcon from '@mui/icons-material/FileDownloadOutlined';
import Button from '@mui/material/Button';
import CircularProgress from '@mui/material/CircularProgress';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Snackbar from '@mui/material/Snackbar';

import { t } from '@/shared/i18n';

import { useAdminConsole } from './api/adminConsoleApi';
import type { AuditQueryFilters, AuditViewMode } from './api/adminAuditApi';
import { downloadAuditTrailExport, type AuditExportFormat } from './api/adminAuditExportApi';

interface AuditTrailExportButtonProps {
  readonly filters: AuditQueryFilters;
  readonly viewMode: AuditViewMode;
}

export function AuditTrailExportButton({ filters, viewMode }: AuditTrailExportButtonProps) {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const [exporting, setExporting] = useState(false);
  const [failed, setFailed] = useState(false);
  const holds = useAdminConsole().holdsAction('audit_trail_view') === true;

  if (!holds) return null;

  const onExport = (format: AuditExportFormat) => {
    setAnchor(null);
    setFailed(false);
    setExporting(true);
    downloadAuditTrailExport(filters, format, viewMode)
      .catch(() => setFailed(true))
      .finally(() => setExporting(false));
  };

  return (
    <>
      <Button
        variant="elitea"
        color="tertiary"
        size="small"
        startIcon={exporting ? <CircularProgress size={14} /> : <FileDownloadOutlinedIcon fontSize="small" />}
        onClick={(event) => setAnchor(event.currentTarget)}
        disabled={exporting}
        sx={{ flexShrink: 0, whiteSpace: 'nowrap' }}
        data-testid="admin-audit-export"
      >
        {t('pages.admin.audit.export.action', 'Export')}
      </Button>
      <Menu anchorEl={anchor} open={anchor !== null} onClose={() => setAnchor(null)}>
        <MenuItem onClick={() => onExport('csv')} data-testid="admin-audit-export-csv">
          {t('pages.admin.audit.export.csv', 'CSV')}
        </MenuItem>
        <MenuItem onClick={() => onExport('json')} data-testid="admin-audit-export-json">
          {t('pages.admin.audit.export.json', 'JSON')}
        </MenuItem>
      </Menu>
      <Snackbar
        open={failed}
        autoHideDuration={6000}
        onClose={() => setFailed(false)}
        message={t('pages.admin.audit.export.error', 'Failed to export the audit trail.')}
        data-testid="admin-audit-export-error"
      />
    </>
  );
}
