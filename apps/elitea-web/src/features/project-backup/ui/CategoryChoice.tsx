/**
 * The list of categories of a backup or a restore, each one a checkbox with its
 * explanation. A category that cannot be chosen stays in the list, disabled,
 * with the reason beside it, so a person sees what exists and why it is off.
 */
import { useId, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import type { BackupCategoryId } from '@/shared/api/generated/model';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { categoryHelp, categoryLabel } from '../model/categories';

export interface CategoryRow {
  readonly category: BackupCategoryId;
  readonly checked: boolean;
  readonly disabled: boolean;
  /** Why the box is disabled, or a note that belongs under an enabled one. */
  readonly note?: string | undefined;
  /** Further lines under the note: what a restore cannot take of the category. */
  readonly details?: readonly string[] | undefined;
  /** A link under the note, for the person who can change what the note names. */
  readonly link?: { readonly href: string; readonly text: string } | undefined;
}

export interface CategoryChoiceProps {
  readonly rows: readonly CategoryRow[];
  readonly onToggle: (category: BackupCategoryId) => void;
  /** The accessible name of the group. */
  readonly label: string;
}

function CategoryItem({ row, onToggle }: { readonly row: CategoryRow; readonly onToggle: CategoryChoiceProps['onToggle'] }): ReactNode {
  const noteId = useId();
  const described = row.note !== undefined || (row.details?.length ?? 0) > 0;
  return (
    <Box sx={itemSx} data-testid={`backup-category-${row.category}`} data-disabled={row.disabled ? 'true' : undefined}>
      <BaseCheckbox
        checked={row.checked}
        disabled={row.disabled}
        onChange={() => onToggle(row.category)}
        aria-label={categoryLabel(row.category)}
        {...(described ? { slotProps: { input: { 'aria-describedby': noteId } } } : {})}
      />
      <Box sx={textSx}>
        <Typography variant="labelMedium" component="div" sx={row.disabled ? mutedSx : undefined}>
          {categoryLabel(row.category)}
        </Typography>
        <Typography variant="bodySmall" component="div" sx={mutedSx}>
          {categoryHelp(row.category)}
        </Typography>
        <Box id={noteId}>
          {row.note === undefined ? null : (
            <Typography variant="bodySmall" component="div" data-testid={`backup-category-${row.category}-note`}>
              {row.note}
            </Typography>
          )}
          {row.link === undefined ? null : (
            <Link href={row.link.href} variant="bodySmall" data-testid={`backup-category-${row.category}-link`}>
              {row.link.text}
            </Link>
          )}
          {row.details?.map((line) => (
            <Typography key={line} variant="bodySmall" component="div" sx={mutedSx}>
              {line}
            </Typography>
          ))}
        </Box>
      </Box>
    </Box>
  );
}

export function CategoryChoice({ rows, onToggle, label }: CategoryChoiceProps): ReactNode {
  return (
    <Box component="fieldset" aria-label={label} sx={listSx}>
      {rows.map((row) => (
        <CategoryItem key={row.category} row={row} onToggle={onToggle} />
      ))}
    </Box>
  );
}

const listSx = { display: 'flex', flexDirection: 'column', gap: 1, border: 0, margin: 0, padding: 0, minWidth: 0 } as const;
const itemSx = { display: 'flex', alignItems: 'flex-start', gap: 1 } as const;
const textSx = { display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0, paddingTop: 1 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
