import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { isEmptyNode } from '@/shared/ui/lib/isEmptyNode';
import { StatusPage } from '@/shared/ui/status-page';

export interface ServicePageTemplateProps {
  /** `data-testid` of the page root. */
  readonly testId: string;
  /** A big lead such as `404`; a page with an icon omits it. */
  readonly code?: string;
  readonly icon?: ReactNode;
  readonly title: string;
  /** The paragraph under the title: what happened and what the person can do. */
  readonly message?: ReactNode;
  /** Parts under the message: a list of roles, a countdown. */
  readonly details?: ReactNode;
  /** The buttons, in reading order. */
  readonly actions?: ReactNode;
  /** The page's min-height; a whole viewport by default. */
  readonly minHeight?: string;
}

// `role.text`: the colour the copies of this paragraph read as `text.secondary`
// (the legacy id of the same token, `shared/brand/tokens/legacy-roles.json`).
const messageSx = (theme: Theme) => ({ color: theme.vars.palette.role.text, margin: 0 });

/**
 * The service page (ADR-0062 stage 3): page not found, no access, something
 * failed, sign in. It is `StatusPage` with its message paragraph, which three
 * pages write by hand today (`routes/__404.tsx`, `AdminAccessDenied.tsx` and
 * `AdminAccessUnavailable.tsx` in `pages/admin`).
 * No screen uses it yet: screens move in stage 5.
 */
export function ServicePageTemplate({ message, details, ...page }: ServicePageTemplateProps): ReactNode {
  return (
    <StatusPage {...page}>
      {isEmptyNode(message) ? null : (
        <Typography component="p" variant="bodyMedium" sx={messageSx}>
          {message}
        </Typography>
      )}
      {details}
    </StatusPage>
  );
}
