import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { EmptyStateIllustration, type EmptyStateArt } from './EmptyStateArt';

/** A page has a picture. A section can have an icon. */
type EmptyStateVisual =
  | { readonly size: 'page'; readonly art?: EmptyStateArt | undefined; readonly icon?: never }
  | { readonly size?: 'section' | undefined; readonly icon?: ReactNode; readonly art?: never };

/** A title, a description, or both. */
type EmptyStateText =
  | { readonly title: string; readonly description?: ReactNode }
  | { readonly title?: undefined; readonly description: ReactNode };

export type EmptyStateProps = EmptyStateVisual &
  EmptyStateText & {
    /** The caller's buttons, in reading order: none, one, or two. */
    readonly actions?: ReactNode;
    readonly 'data-testid'?: string | undefined;
  };

/** Conditional props do not reserve an empty box. */
function isEmpty(node: ReactNode): boolean {
  return node === null || node === undefined || node === false || node === '';
}

/** The shared empty list or section (ADR-0062 decision 4, stage 2a). */
export function EmptyState(props: EmptyStateProps): ReactNode {
  // The type requires a title or a description, but not a non-empty one: with
  // neither, a picture or buttons with no explanation is worse than nothing.
  if (isEmpty(props.title) && isEmpty(props.description)) return null;
  return <EmptyStateBody {...props} />;
}

function EmptyStateBody({
  size = 'section',
  art,
  icon,
  title,
  description,
  actions,
  'data-testid': testId,
}: EmptyStateProps): ReactNode {
  const page = size === 'page';
  return (
    <Box
      data-testid={testId}
      sx={{
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'center',
        justifyContent: 'center',
        textAlign: 'center',
        gap: 2,
        py: 6,
        px: page ? 3 : 6,
        ...(page ? { width: '100%', height: '100%', minHeight: 0 } : { flex: 1 }),
      }}
    >
      {page ? (
        <EmptyStateIllustration art={art} />
      ) : isEmpty(icon) ? null : (
        <Box
          aria-hidden
          sx={(theme) => ({
            display: 'flex',
            color: theme.vars.palette.role.textMuted,
            '& svg': { width: '2rem', height: '2rem' },
          })}
        >
          {icon}
        </Box>
      )}
      {isEmpty(title) ? null : (
        <Typography
          component="span"
          variant={page ? 'headingMedium' : 'headingSmall'}
          sx={(theme) => ({ color: theme.vars.palette.role.text })}
        >
          {title}
        </Typography>
      )}
      {isEmpty(description) ? null : (
        <Typography
          component="div"
          variant="bodyMedium"
          sx={(theme) => ({ color: theme.vars.palette.role.text, maxWidth: page ? '28rem' : '25rem' })}
        >
          {description}
        </Typography>
      )}
      {isEmpty(actions) ? null : (
        <Box
          sx={{
            display: 'flex',
            flexDirection: page ? 'column' : 'row',
            alignItems: 'center',
            justifyContent: 'center',
            flexWrap: 'wrap',
            gap: 1.5,
            ...(page && { mt: 1 }),
          }}
        >
          {actions}
        </Box>
      )}
    </Box>
  );
}
