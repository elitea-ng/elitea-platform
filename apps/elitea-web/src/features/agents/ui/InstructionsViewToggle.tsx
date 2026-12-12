import type { ReactNode } from 'react';
import { useMemo } from 'react';

import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { ClipboardIcon } from '@/shared/ui/icons/clipboard-icon';
import { CodeIcon } from '@/shared/ui/icons/code-icon';
import { OpenEyeIcon } from '@/shared/ui/icons/open-eye-icon';
import { Markdown } from '@/shared/ui/Markdown';
import { TabGroupButton, type TabGroupButtonItem } from '@/shared/ui/TabGroupButton';

/**
 * The agent Instructions field's Preview / Edit switch (issue 3577), the v1
 * `MarkdownViewToggle` (`[fsd]/shared/ui/tab-group-button/MarkdownViewToggle.jsx`)
 * as the agent Instructions toolbar uses it: two icon buttons, Preview first.
 *
 * A new agent opens in Edit; a saved agent opens in Preview, which shows the
 * instructions as rendered Markdown with no editor, no full-screen button and
 * no mention lists. Copy and Full screen show in Edit only, as in v1.
 */
export type InstructionsViewMode = 'edit' | 'preview';

interface InstructionsViewToggleProps {
  readonly value: InstructionsViewMode;
  readonly onChange: (mode: InstructionsViewMode) => void;
}

export function InstructionsViewToggle({ value, onChange }: InstructionsViewToggleProps): ReactNode {
  const items: TabGroupButtonItem[] = useMemo(
    () => [
      {
        value: 'preview',
        label: t('features.agents.instructionsInput.previewMode', 'Preview mode'),
        icon: <OpenEyeIcon />,
        iconOnly: true,
      },
      {
        value: 'edit',
        label: t('features.agents.instructionsInput.editMode', 'Edit mode'),
        icon: <CodeIcon />,
        iconOnly: true,
      },
    ],
    [],
  );
  return (
    <TabGroupButton
      items={items}
      value={value}
      onChange={(next) => onChange(next === 'preview' ? 'preview' : 'edit')}
      ariaLabel={t('features.agents.instructionsInput.viewMode', 'Instructions view')}
    />
  );
}

/** Copies the instructions (Edit mode's toolbar, v1 `MarkdownEditorActions`). */
export function InstructionsCopyButton({ value }: { readonly value: string }): ReactNode {
  const label = t('features.agents.instructionsInput.copy', 'Copy instructions');
  return (
    <Tooltip title={label}>
      <span>
        <IconButton
          size="small"
          aria-label={label}
          data-testid="agent-instructions-copy-button"
          disabled={value === ''}
          onClick={() => void handleCopy(value)}
        >
          <ClipboardIcon />
        </IconButton>
      </span>
    </Tooltip>
  );
}

/** The rendered instructions, or a note when there are none yet. HTML in the text is not rendered. */
export function InstructionsPreview({ instructions }: { readonly instructions: string }): ReactNode {
  return (
    <Box
      data-testid="agent-instructions-preview"
      sx={previewSx}
    >
      {instructions.trim() === '' ? (
        <Typography
          variant="bodyMedium"
          sx={emptySx}
        >
          {t('features.agents.instructionsInput.emptyPreview', 'No instructions yet.')}
        </Typography>
      ) : (
        <Markdown renderHtml={false}>{instructions}</Markdown>
      )}
    </Box>
  );
}

const previewSx: SxProps<Theme> = (theme: Theme) => ({
  minHeight: theme.spacing(8),
  padding: theme.spacing(1, 1.5),
  borderRadius: theme.vars.shape.radiusLg,
  border: `1px solid ${theme.vars.palette.role.border}`,
  overflowWrap: 'anywhere',
});

const emptySx: SxProps<Theme> = { color: 'role.textMuted' };
