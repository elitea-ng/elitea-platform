import type { MouseEvent, ReactNode } from 'react';

import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import OpenInNewIcon from '@mui/icons-material/OpenInNew';
import PlaylistRemoveIcon from '@mui/icons-material/PlaylistRemove';
import RemoveCircleOutlinedIcon from '@mui/icons-material/RemoveCircleOutlined';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';

/**
 * The actions every table names the same way. `remove` ends a relation (a binding, a
 * list entry, an override) and the thing itself stays; `delete` is for a thing that
 * no longer exists afterwards. `custom` brings its own label and icon.
 */
export type RowActionKind = 'open' | 'edit' | 'revoke' | 'remove' | 'delete' | 'custom';

interface RowActionBase {
  readonly onClick: () => void;
  readonly disabled?: boolean | undefined;
  /** Shown in place of the label while the action is disabled: why it is. */
  readonly disabledReason?: string | undefined;
  readonly 'data-testid'?: string | undefined;
}

export type RowAction =
  | (RowActionBase & { readonly kind: Exclude<RowActionKind, 'custom'> })
  | (RowActionBase & {
      readonly kind: 'custom';
      readonly label: string;
      readonly icon: ReactNode;
      /** A refusing or removing action: it goes last, in the danger colour. */
      readonly danger?: boolean | undefined;
    });

const DANGER_KINDS: ReadonlySet<RowActionKind> = new Set(['revoke', 'remove', 'delete']);

function isDanger(action: RowAction): boolean {
  return action.kind === 'custom' ? action.danger === true : DANGER_KINDS.has(action.kind);
}

function labelOf(action: RowAction): string {
  switch (action.kind) {
    case 'open':
      return t('shared.ui.gridTable.action.open', 'Open');
    case 'edit':
      return t('shared.ui.gridTable.action.edit', 'Edit');
    case 'revoke':
      return t('shared.ui.gridTable.action.revoke', 'Revoke');
    case 'remove':
      return t('shared.ui.gridTable.action.remove', 'Remove');
    case 'delete':
      return t('shared.ui.gridTable.action.delete', 'Delete');
    case 'custom':
      return action.label;
  }
}

function iconOf(action: RowAction): ReactNode {
  switch (action.kind) {
    case 'open':
      return <OpenInNewIcon fontSize="small" />;
    case 'edit':
      return <EditOutlinedIcon fontSize="small" />;
    case 'revoke':
      return <RemoveCircleOutlinedIcon fontSize="small" />;
    case 'remove':
      return <PlaylistRemoveIcon fontSize="small" />;
    case 'delete':
      return <DeleteOutlinedIcon fontSize="small" />;
    case 'custom':
      return action.icon;
  }
}

/** The dangerous actions after the others; the order inside each group is the caller's. */
export function orderRowActions(actions: readonly RowAction[]): RowAction[] {
  return [...actions.filter((action) => !isDanger(action)), ...actions.filter(isDanger)];
}

export interface RowActionsProps {
  /** The row's name: every button is named "<action>: <name>" for a screen reader. */
  readonly rowName: string;
  readonly actions: readonly RowAction[];
  readonly 'data-testid'?: string | undefined;
}

/**
 * The buttons at the right end of a row: the same icon and label for the same
 * action on every page, the dangerous one last. They are real buttons, so the
 * keyboard reaches them, and a click does not open the row.
 */
export function RowActions({ rowName, actions, 'data-testid': testId }: RowActionsProps): ReactNode {
  return (
    <Box
      data-testid={testId}
      sx={{ display: 'flex', alignItems: 'center', justifyContent: 'flex-end', gap: 0.5 }}
      onClick={(event: MouseEvent) => {
        event.stopPropagation();
      }}
    >
      {orderRowActions(actions).map((action) => {
        const label = labelOf(action);
        return (
          <Tooltip key={action.kind === 'custom' ? `custom:${label}` : action.kind} title={label}>
            <span>
              <IconButton
                size="small"
                aria-label={t('shared.ui.gridTable.action.named', '{{action}}: {{name}}', {
                  action: label,
                  name: rowName,
                })}
                disabled={action.disabled}
                data-testid={action['data-testid']}
                sx={isDanger(action) ? { color: 'role.danger' } : undefined}
                onClick={action.onClick}
              >
                {iconOf(action)}
              </IconButton>
            </span>
          </Tooltip>
        );
      })}
    </Box>
  );
}
