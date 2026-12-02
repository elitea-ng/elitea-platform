/**
 * Admin › People and access › Access (ADR-0059 decision 6, the Access item:
 * "administrators, roles, tokens, the raw matrix as a tab"; R3.9a, R3.9b and
 * R3.9c, issues 2540, 2615 and 2616).
 *
 * One item, with tabs, the selected one in the URL (`?tab=`):
 *
 *  - Administrators: every holder of an administration role with all their
 *    roles, and the change of that set (`./AccessAdministrators`), with the
 *    access review export under it (`./AccessReviewExport`, R4.3);
 *  - Roles: each role as the console items it opens, with its seed status
 *    (`./AccessRoles`), and the custom roles that still hold a legacy
 *    permission (`./AccessLegacyPermissions`, R4.5);
 *  - Compare: two roles side by side (`./AccessCompare`);
 *  - Tokens: the personal access tokens with administration access
 *    (`./AccessTokens`);
 *  - Break-glass account: the reserved account and the sealed credentials,
 *    for a holder of `access.breakglass.manage` only (`./AccessBreakGlass`);
 *  - Posture: the access posture list (`./AdminAccessPosture`), for a holder
 *    of `access.roles.view`;
 *  - Matrix: the raw permission matrix (`./Roles`), for a holder of
 *    `configuration.roles.permissions.view`. `/roles` opens this tab.
 *
 * Which tabs show is presentation only, read from the injected permission
 * list; every read is gated by the server. When that list is not the
 * caller's, every tab but Break-glass shows and the server decides: the
 * break-glass list is audited on every read, so it is never read on a guess.
 */
import type { ReactNode } from 'react';

import { useNavigate, useSearch } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AccessAdministrators } from './AccessAdministrators';
import { AccessBreakGlass } from './AccessBreakGlass';
import { AccessCompare } from './AccessCompare';
import { AccessLegacyPermissions } from './AccessLegacyPermissions';
import { AccessReviewExport } from './AccessReviewExport';
import { AccessRoles } from './AccessRoles';
import { accessTabLabel, accessTabLocation, MATRIX_TAB, showsBreakGlassTab, visibleAccessTabs, type AccessTab } from './accessTabs';
import { AccessTokens } from './AccessTokens';
import { AdminAccessPosture } from './AdminAccessPosture';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminConsole } from './api/adminConsoleApi';
import { AdminRoles } from './Roles';

function TabBody({ tab }: { readonly tab: AccessTab }): ReactNode {
  switch (tab) {
    case 'administrators':
      return (
        <>
          <AccessAdministrators />
          <AccessReviewExport />
        </>
      );
    case 'roles':
      return (
        <>
          <AccessRoles />
          <AccessLegacyPermissions />
        </>
      );
    case 'compare':
      return <AccessCompare />;
    case 'tokens':
      return <AccessTokens />;
    case 'break-glass':
      return <AccessBreakGlass />;
    case 'posture':
      return <AdminAccessPosture />;
    case 'matrix':
      return <AdminRoles />;
  }
}

/** The selected tab: the URL's when this caller is shown it, else the first shown; none when no tab is. */
function selectedTab(requested: unknown, visible: readonly AccessTab[]): AccessTab | undefined {
  return visible.find((tab) => tab === requested) ?? visible[0];
}

interface AccessTabsProps {
  readonly tab: AccessTab;
  readonly visible: readonly AccessTab[];
}

function AccessTabs({ tab, visible }: AccessTabsProps): ReactNode {
  const navigate = useNavigate();
  return (
    <>
      <Tabs
        value={tab}
        onChange={(_event, next: AccessTab) => void navigate(accessTabLocation(next))}
        variant="scrollable"
        aria-label={t('pages.admin.nav.access', 'Access')}
        data-testid="admin-access-tabs"
        sx={{ minHeight: '2.5rem', flexShrink: 0 }}
      >
        {visible.map((entry) => (
          <Tab
            key={entry}
            value={entry}
            label={accessTabLabel(entry)}
            data-testid={`admin-access-tab-${entry}`}
            sx={{ textTransform: 'none', minHeight: '2.5rem' }}
          />
        ))}
      </Tabs>
      {/* The matrix places its own notice under its heading. */}
      {tab === MATRIX_TAB ? null : <AdminViewOnlyNotice />}
      <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5, flex: 1, minHeight: 0 }}>
        <TabBody tab={tab} />
      </Box>
    </>
  );
}

function AccessBody({ visible, tab }: { readonly visible: readonly AccessTab[]; readonly tab: AccessTab | undefined }): ReactNode {
  return (
    <>
      {showsBreakGlassTab(visible) ? null : (
        <Typography variant="bodySmall" color="role.text" data-testid="admin-access-break-glass-hidden">
          {t(
            'pages.admin.access.breakGlassHidden',
            'The reserved break-glass account and the sealed credentials are shown only to holders of access.breakglass.manage.',
          )}
        </Typography>
      )}
      {tab === undefined ? (
        <Alert severity="info" data-testid="admin-access-no-tab">
          {t(
            'pages.admin.access.noTab',
            'Your roles open this page, but none of its views: reading them needs access.roles.view or the permission matrix permission.',
          )}
        </Alert>
      ) : (
        <AccessTabs tab={tab} visible={visible} />
      )}
    </>
  );
}

export function AdminAccess(): ReactNode {
  const search: { readonly tab?: unknown } = useSearch({ strict: false });
  const { holdsAction, status } = useAdminConsole();
  const visible = visibleAccessTabs(holdsAction);
  // No tab is chosen before the document answers: a deep link to a tab the
  // document opens would otherwise land on another one and read it first.
  const pending = status === 'pending';
  const tab = pending ? undefined : selectedTab(search.tab, visible);
  return (
    <AdminWritable itemId={ADMIN_ITEM.access}>
      <DrawerPage sx={{ padding: '1rem 1.5rem', gap: 1.5 }} data-testid="admin-access-page" data-tab={tab ?? ''}>
        <Typography variant="headingLarge" component="h1">
          {t('pages.admin.nav.access', 'Access')}
        </Typography>
        <Typography variant="bodySmall" color="role.text">
          {t(
            'pages.admin.access.subtitleTabs',
            'Who holds which administration role, what each role can do, and the credentials that carry administration access.',
          )}
        </Typography>
        {pending ? <LinearProgress data-testid="admin-access-loading" /> : <AccessBody visible={visible} tab={tab} />}
      </DrawerPage>
    </AdminWritable>
  );
}
