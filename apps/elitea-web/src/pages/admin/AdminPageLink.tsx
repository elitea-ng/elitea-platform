/**
 * A link to another console page that also works where no router is mounted
 * (the page tests of Audit and Configuration render a page alone): with a
 * router it is a router link, without one a plain link inside the console's
 * base path.
 */
import type { ReactNode } from 'react';

import { Link as RouterLink, useRouter } from '@tanstack/react-router';

import Link from '@mui/material/Link';

import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';

export interface AdminPageLinkProps {
  readonly to: string;
  /** The query of the address, when the page reads one. */
  readonly search?: Readonly<Record<string, string>>;
  readonly testId: string;
  readonly children: ReactNode;
}

function plainHref(to: string, search: AdminPageLinkProps['search']): string {
  const query = search === undefined ? '' : `?${new URLSearchParams(search).toString()}`;
  return `${SECURITY_SIGNALS_CONSOLE.base}${to}${query}`;
}

export function AdminPageLink({ to, search, testId, children }: AdminPageLinkProps): ReactNode {
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | undefined;
  if (router === undefined || router === null) {
    return (
      <Link href={plainHref(to, search)} variant="bodyMedium" data-testid={testId}>
        {children}
      </Link>
    );
  }
  // The admin route tree is built by hand, so the generated route types do not know its pages.
  const target: { to: string; search?: never } = { to, search: search as never };
  return (
    <Link component={RouterLink} {...target} variant="bodyMedium" data-testid={testId}>
      {children}
    </Link>
  );
}
