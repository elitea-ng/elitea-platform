import type { ReactNode } from 'react';

import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import { ProjectConnectionPanel } from './ProjectConnectionPanel';

export interface HowToCallDialogProps {
  readonly open: boolean;
  readonly projectId: string;
  /** Copy the project's configuration (address, id and the default model) as JSON. */
  readonly onCopy: () => void;
  readonly onClose: () => void;
}

/** The connection details and samples, in a dialog that keeps the page behind it where it was. */
export function HowToCallDialog({ open, projectId, onCopy, onClose }: HowToCallDialogProps): ReactNode {
  return (
    <BaseModal
      open={open}
      variant="complex"
      fullscreen="wide"
      title={t('ai-providers.howTo.title', 'How to call this project')}
      onClose={onClose}
      header={{
        actions: (
          <Tooltip title={t('ai-configuration.copyConfigurationTooltip', 'Copy configuration')} placement="top">
            <IconButton color="secondary" onClick={onCopy} aria-label={t('ai-configuration.copyConfigurationTooltip', 'Copy configuration')} data-testid="copy-configuration">
              <ContentCopyIcon fontSize="small" />
            </IconButton>
          </Tooltip>
        ),
      }}
      data-testid="how-to-call-dialog"
      actions={{ node: <Box /> }}
      content={
        <Box sx={{ height: '70vh', minHeight: 0, display: 'flex', flexDirection: 'column' }}>
          <ProjectConnectionPanel projectId={projectId} />
        </Box>
      }
    />
  );
}
