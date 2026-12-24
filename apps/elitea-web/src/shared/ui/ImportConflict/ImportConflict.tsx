/**
 * The words and the look the two import dialogs share (#4508 skills, #4509
 * toolkits): a notice that something the file holds already exists, with the
 * facts in order (what exists, since when, what the choice does), and a list
 * of the matches when there is more than one so the person picks the one the
 * choice applies to. Both dialogs draw their conflicts with these parts, so a
 * skill and a toolkit read the same.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

/** An ISO time as a date in the person's language; the text itself when it does not parse. */
function formatImportDate(iso: string): string {
  const parsed = new Date(iso);
  return Number.isNaN(parsed.getTime()) ? iso : new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' }).format(parsed);
}

/** "Created {{date}}", the line every match carries. */
export function createdOnText(iso: string): string {
  return t('shared.ui.importConflict.created', 'Created {{date}}', { date: formatImportDate(iso) });
}

export interface ImportConflictNoticeProps {
  readonly title: string;
  /** The facts, one line each, in the order they are read. */
  readonly lines: readonly string[];
  readonly children?: ReactNode;
  readonly testId: string;
}

/** The notice a conflict opens with: a title and its lines in one bordered block. */
export function ImportConflictNotice({ title, lines, children, testId }: ImportConflictNoticeProps): ReactNode {
  return (
    <Box component="section" aria-label={title} data-testid={testId} sx={noticeSx}>
      <Typography component="h3" variant="headingSmall" sx={titleSx}>
        {title}
      </Typography>
      {lines.map((line) => (
        <Typography key={line} variant="bodySmall" sx={lineSx}>
          {line}
        </Typography>
      ))}
      {children}
    </Box>
  );
}

export interface ImportMatchOption {
  readonly id: string;
  /** The option's words: the name the existing item stores, or the choice ("Create a new one"). */
  readonly name: string;
  /** When the existing item was created; absent for a choice that is not an item. */
  readonly createdAt?: string | undefined;
  /** Why this match cannot be chosen, said next to it. */
  readonly disabledReason?: string | undefined;
}

export interface ImportMatchListProps {
  readonly legend: string;
  readonly options: readonly ImportMatchOption[];
  readonly value: string | undefined;
  readonly onChange: (id: string) => void;
  readonly testId: string;
}

/** The matches as radios, each with its created date: the one picked is the one the choice applies to. */
export function ImportMatchList({ legend, options, value, onChange, testId }: ImportMatchListProps): ReactNode {
  return (
    <RadioGroup aria-label={legend} value={value ?? ''} onChange={(event) => onChange(event.target.value)} data-testid={testId}>
      {options.map((option) => (
        <FormControlLabel
          key={option.id}
          value={option.id}
          control={<Radio size="small" />}
          disabled={option.disabledReason !== undefined}
          data-testid={`${testId}-${option.id}`}
          label={<OptionLabel option={option} />}
        />
      ))}
    </RadioGroup>
  );
}

function OptionLabel({ option }: { readonly option: ImportMatchOption }): ReactNode {
  const detail = [option.createdAt === undefined ? undefined : createdOnText(option.createdAt), option.disabledReason].filter((part) => part !== undefined).join(' · ');
  return (
    <Box component="span" sx={optionSx}>
      <Typography component="span" variant="labelMedium">
        {option.name}
      </Typography>
      {detail !== '' && (
        <Typography component="span" variant="bodySmall" sx={lineSx}>
          {detail}
        </Typography>
      )}
    </Box>
  );
}

const noticeSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing(1),
  padding: theme.spacing(1.5),
  minWidth: 0,
  border: `1px solid ${theme.vars.palette.role.warning}`,
  borderRadius: theme.vars.shape.radiusMd,
  backgroundColor: theme.vars.palette.role.surface,
});
const titleSx: SxProps<Theme> = { m: 0, color: 'role.text', overflowWrap: 'anywhere' };
const lineSx: SxProps<Theme> = { color: 'role.textMuted', overflowWrap: 'anywhere' };
const optionSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minWidth: 0 };
