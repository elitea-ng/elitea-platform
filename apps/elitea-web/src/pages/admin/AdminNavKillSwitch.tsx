/**
 * The pinned "Open Kill switch" link at the foot of the menu, in every work
 * view, for a person whose capability document opens that page. It is a link
 * to the page and does nothing else: stopping an agent is still done on the
 * page, behind the page's own gate. Collapsed, it is a red icon with a tooltip
 * and the same accessible name.
 */
import type { ReactNode } from 'react';

import StopCircleOutlinedIcon from '@mui/icons-material/StopCircleOutlined';

import { t } from '@/shared/i18n';

import { AdminNavLink } from './AdminNavLink';

export interface AdminNavKillSwitchProps {
  /** The address of the page, from the page table. */
  readonly to: string;
  readonly collapsed: boolean;
  readonly active: boolean;
}

export function AdminNavKillSwitch({ to, collapsed, active }: AdminNavKillSwitchProps): ReactNode {
  return (
    <AdminNavLink
      to={to}
      name="open-kill-switch"
      label={t('pages.admin.nav.openKillSwitch', 'Open Kill switch')}
      icon={StopCircleOutlinedIcon}
      active={active}
      collapsed={collapsed}
      danger
    />
  );
}
