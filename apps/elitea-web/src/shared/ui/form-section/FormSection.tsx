import { useId, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { isEmptyNode } from '../lib/isEmptyNode';

/** The heading levels a section can take: `h2` under a page title, deeper when the section sits under another heading. */
export type FormSectionHeadingLevel = 2 | 3 | 4;

const HEADING_TAG = { 2: 'h2', 3: 'h3', 4: 'h4' } as const satisfies Record<FormSectionHeadingLevel, string>;

/** The type requires a level; a JavaScript caller or a cast that gives none still gets a heading `aria-labelledby` can name. */
const FALLBACK_HEADING_TAG = HEADING_TAG[2];

/**
 * The types cannot refuse an empty name or a cast level, so development and tests report each mistake once; a
 * production build removes the branch (`import.meta.env.DEV` is false there).
 */
const reported = new Set<string>();
function reportOnce(message: string): void {
  if (!import.meta.env.DEV || reported.has(message)) return;
  reported.add(message);
  console.error(message);
}

export interface FormSectionProps {
  /**
   * The section's heading. It also names the section for assistive technology, so give it text: an empty title draws
   * no heading and leaves the section without a name (reported in development).
   */
  readonly title: ReactNode;
  /**
   * A short explanation under the heading, in a `<div>`, so a list or a second paragraph is valid HTML too. It also
   * describes the section (`aria-describedby`), so a screen reader that moves to the section reads it with the name.
   */
  readonly description?: ReactNode;
  /**
   * The heading's level: 2 right under the page title, 3 or 4 when the section sits under another heading, such as a
   * tab's. Required: the level depends on where the section is placed, and a default would put a section under a tab
   * at the tab's own level without a word.
   */
  readonly headingLevel: FormSectionHeadingLevel;
  /** The fields, one under another. Put fields that may stand side by side in `FormFields`. */
  readonly children: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

/**
 * One section of a form: a heading, an optional explanation, then the fields (ADR-0062 decision 4, stage 2a).
 * Taken from the agent settings sections of issue 3137 (`pages/agents/ui/meta`): the same spacing, width and outline.
 * It sets no outer margin, like the other `shared/ui` blocks: the parent spaces the sections and what follows them.
 */
export function FormSection({
  title,
  description,
  headingLevel,
  children,
  'data-testid': testId,
}: FormSectionProps): ReactNode {
  const headingId = useId();
  const descriptionId = useId();
  const hasTitle = !isEmptyNode(title);
  const hasDescription = !isEmptyNode(description);
  const headingTag = HEADING_TAG[headingLevel] as (typeof HEADING_TAG)[FormSectionHeadingLevel] | undefined;
  if (!hasTitle) reportOnce('FormSection: give it a title; without one the section has no heading and no name.');
  if (headingTag === undefined) reportOnce('FormSection: give it a headingLevel of 2, 3 or 4; without one it takes 2.');
  return (
    <Box
      component="section"
      aria-labelledby={hasTitle ? headingId : undefined}
      aria-describedby={hasDescription ? descriptionId : undefined}
      data-testid={testId}
      sx={{
        display: 'flex',
        flexDirection: 'column',
        gap: 1.5,
        maxWidth: '48rem',
      }}
    >
      {hasTitle ? (
        <Typography
          id={headingId}
          component={headingTag ?? FALLBACK_HEADING_TAG}
          variant="headingSmall"
        >
          {title}
        </Typography>
      ) : null}
      {hasDescription ? (
        <Typography
          id={descriptionId}
          component="div"
          variant="bodySmall"
          sx={(theme) => ({ color: theme.vars.palette.role.textMuted })}
        >
          {description}
        </Typography>
      ) : null}
      {children}
    </Box>
  );
}

export interface FormFieldsProps {
  readonly children: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

/**
 * Fields side by side: columns of at least 14rem that wrap to one column on a narrow screen. `auto-fill` on purpose: a
 * row with fewer fields keeps the column width and leaves the rest empty, so fields line up across rows and sections, as
 * in the agent settings this is taken from; `auto-fit` would stretch two fields over three columns.
 */
export function FormFields({ children, 'data-testid': testId }: FormFieldsProps): ReactNode {
  return (
    <Box
      data-testid={testId}
      sx={{
        display: 'grid',
        gridTemplateColumns: 'repeat(auto-fill, minmax(min(100%, 14rem), 1fr))',
        gap: 2,
      }}
    >
      {children}
    </Box>
  );
}

export interface FormFieldsetProps {
  /**
   * The group's name, as a `<legend>`: assistive technology reads it with each field of the group. Give it text: an
   * empty legend draws no element and leaves the group without a name (reported in development).
   */
  readonly legend: ReactNode;
  readonly children: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

/** A group of fields under one name (a time range, a set of checkboxes), without the browser's fieldset frame. */
export function FormFieldset({ legend, children, 'data-testid': testId }: FormFieldsetProps): ReactNode {
  const hasLegend = !isEmptyNode(legend);
  if (!hasLegend) reportOnce('FormFieldset: give it a legend; without one the group has no name.');
  return (
    <Box
      component="fieldset"
      data-testid={testId}
      sx={{
        border: 0,
        padding: 0,
        margin: 0,
        minWidth: 0,
        display: 'flex',
        flexDirection: 'column',
        gap: 1,
      }}
    >
      {/*
        The browser draws a fieldset's first <legend> on the frame, outside the flex box of its parts, so the gap above
        does not reach it: without its own margin the legend sits on the first field and the label an outlined field
        floats over its top edge. The browser's 2px inline padding would also move it off the heading's left edge.
      */}
      {hasLegend ? (
        <Typography
          component="legend"
          variant="labelMedium"
          sx={{ padding: 0, marginBottom: 1 }}
        >
          {legend}
        </Typography>
      ) : null}
      {children}
    </Box>
  );
}
