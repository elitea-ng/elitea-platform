/**
 * The link from the evidence pages (Audit, Security signals) to the page that
 * lists who holds administration roles: Access, Administrators (issue 4617).
 * Access is in "People and access", which an auditor does not look under, so
 * the pages that name an actor say where the roles are. It shows only when the
 * capability document opens Access: a link to a refused page is not offered.
 */
import type { ReactNode } from 'react';

import { t } from '@/shared/i18n';

import { AdminPageLink } from './AdminPageLink';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminItemAccess } from './adminWriteAccess';

const ACCESS_PATH = '/access';
const ADMINISTRATORS_TAB = { tab: 'administrators' } as const;

export function AdminAccessLink(): ReactNode {
  const level = useAdminItemAccess(ADMIN_ITEM.access);
  if (level === undefined || level === 'none') return null;
  return (
    <AdminPageLink to={ACCESS_PATH} search={ADMINISTRATORS_TAB} testId="admin-access-link">
      {t('pages.admin.accessLink.label', 'Who holds admin roles')}
    </AdminPageLink>
  );
}
