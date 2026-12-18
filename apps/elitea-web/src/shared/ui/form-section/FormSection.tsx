import { useId, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { isEmptyNode } from '../lib/isEmptyNode';

/** The heading levels a section can take: `h2` under a page title, deeper when the section sits under another heading. */
export type FormSectionHeadingLevel = 2 | 3 | 4;

const HEADING_TAG = { 2: 'h2', 3: 'h3', 4: 'h4' } as const satisfies Record<FormSectionHeadingLevel, string>;

export interface FormSectionProps {
  /** The section's heading. It also names the section for assistive technology. */
  readonly title: ReactNode;
  /** A short explanation under the heading, in a `<div>`, so a list or a second paragraph is valid HTML too. */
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
  return (
    <Box
      component="section"
      aria-labelledby={headingId}
      data-testid={testId}
      sx={{
        display: 'flex',
        flexDirection: 'column',
        gap: 1.5,
        maxWidth: '48rem',
      }}
    >
      <Typography
        id={headingId}
        component={HEADING_TAG[headingLevel]}
        variant="headingSmall"
      >
        {title}
      </Typography>
      {isEmptyNode(description) ? null : (
        <Typography
          component="div"
          variant="bodySmall"
          sx={(theme) => ({ color: theme.vars.palette.role.textMuted })}
        >
          {description}
        </Typography>
      )}
      {children}
    </Box>
  );
}

export interface FormFieldsProps {
  readonly children: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

/** Fields side by side: columns of at least 14rem that wrap to one column on a narrow screen. */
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
  /** The group's name, as a `<legend>`: assistive technology reads it with each field of the group. */
  readonly legend: ReactNode;
  readonly children: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

/** A group of fields under one name (a time range, a set of checkboxes), without the browser's fieldset frame. */
export function FormFieldset({ legend, children, 'data-testid': testId }: FormFieldsetProps): ReactNode {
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
      <Typography
        component="legend"
        variant="labelMedium"
        sx={{ padding: 0, marginBottom: 1 }}
      >
        {legend}
      </Typography>
      {children}
    </Box>
  );
}
