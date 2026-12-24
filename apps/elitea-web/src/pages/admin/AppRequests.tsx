/**
 * Admin › App and project requests — unit A14, issue #200.
 *
 * Reference (read-only): `frontends/admin_ui/frontend/src/pages/AppRequestsPage/`.
 * Rewritten against this app's stack: Redux Toolkit → TanStack Query
 * (`./api/adminAppRequestsApi`), axios → `eliteaFetch`, react-router → TanStack
 * Router (`./router`), MUI 7 → 9. State and handlers live in
 * `./useAdminAppRequestsPage`.
 *
 * ## What a row on this page is
 *
 * A user asked for access to something the application catalogue offers but
 * their project is not configured for — the "Request Access" button on a
 * catalogue card. `centry.moderation_state` is a generic access-request table,
 * NOT the prompt/application publish moderation, which is a different mechanism
 * on application versions and never touches these rows. The queue also holds
 * requests for a new project.
 *
 * ## What approving does, stated because it decides what this page may claim
 *
 * For an application request it records the operator's answer and TELLS the
 * requester: the decision writes a `centry.notifications` row in the same
 * transaction as the status change. It does not itself grant a capability —
 * nothing reads an approved row and unlocks anything, and a catalogue card's
 * real gate is whether a toolkit schema exists for it. So the two buttons say
 * "approve" and "reject", and the page says what that means.
 *
 * A Project Request (`issue_type` "Project Request", #871) is the exception:
 * approving it CREATES the project, with the requester as its administrator
 * (`decideProjectRequest`). It is the one decision that asks first
 * (`./ApproveProjectRequestDialog.tsx`) and says so.
 *
 * ## What this page replaces
 *
 * All four endpoints behind this surface were unusable before this unit. The
 * queue read was a stub returning a fixed empty page, the decision had no route
 * at all, and the product-side pair that fills the queue answered
 * `{"status":"approved"}` to every caller while its POST created nothing — so
 * the catalogue's Request Access button wrote nowhere and the gate it feeds
 * always said yes. See
 * `services/elitea-main/internal/api/v2/moderation/requests.go`.
 *
 * ## Authorisation
 *
 * The capability document (`./api/adminConsoleApi`) is presentation state and
 * never a gate. The read is gated server-side on `admin.moderation` and
 * the decision on `admin.moderation.edit`, resolved from `auth_core__user_role`
 * per request.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import MenuItem from '@mui/material/MenuItem';
import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AdminPager } from './AdminPager';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { AppRequestsTable } from './AppRequestsTable';
import { ApproveProjectRequestDialog } from './ApproveProjectRequestDialog';
import { RejectAppRequestDialog } from './RejectAppRequestDialog';
import {
  ADMIN_APP_REQUESTS_PAGE_SIZE,
  useAdminAppRequestsPage,
  type AppRequestStatusFilter,
} from './useAdminAppRequestsPage';


const TAB_SX = { textTransform: 'none', minHeight: '2.5rem' } as const;

/** The status filter's four positions, in the order they are drawn. */
const STATUS_TABS: readonly AppRequestStatusFilter[] = ['pending', 'approved', 'rejected', 'all'];

function statusTabLabel(filter: AppRequestStatusFilter): string {
  switch (filter) {
    case 'pending':
      return t('pages.admin.appRequests.tab.pending', 'Pending');
    case 'approved':
      return t('pages.admin.appRequests.tab.approved', 'Approved');
    case 'rejected':
      return t('pages.admin.appRequests.tab.rejected', 'Rejected');
    case 'all':
      return t('pages.admin.appRequests.tab.all', 'All');
  }
}

function savedText(status: string): string {
  return status === 'approved'
    ? t('pages.admin.appRequests.saved.approved', 'Request approved. The user has been notified.')
    : t('pages.admin.appRequests.saved.rejected', 'Request rejected. The user has been notified.');
}

/** The page under the read-only wrapper (R3.4b, issue 2613). */
export function AdminAppRequests() {
  return (
    <AdminWritable itemId={ADMIN_ITEM.appRequests}>
      <AppRequestsPage />
    </AdminWritable>
  );
}

function AppRequestsPage() {
  const state = useAdminAppRequestsPage();

  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem', gap: '0.75rem' }}>
      <Box
        sx={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          gap: '1rem',
          flexWrap: 'wrap',
        }}
      >
        <Typography variant="headingLarge" component="h1">
          {t('pages.admin.nav.accessRequests', 'App and project requests')}
        </Typography>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
          {/*
            Server-side, via the `issue_type` param the queue endpoint has
            always accepted (`requests.go`'s `queueFilters`) — no client sent
            it before this control. Options come from a bounded, unfiltered
            sample (`useAdminAppRequestsPage`'s header explains why), not from
            a fixed enum: the queue is issue-type-agnostic by design, so there
            is no closed set of labels to hardcode.
          */}
          <TextField
            select
            size="small"
            label={t('pages.admin.appRequests.filter.issueType', 'Issue Type')}
            value={state.issueTypeFilter}
            onChange={(event) => state.onIssueTypeFilterChange(event.target.value)}
            sx={{ minWidth: '11rem' }}
            data-testid="admin-app-requests-issue-type-filter"
          >
            <MenuItem value="">
              {t('pages.admin.appRequests.filter.allIssueTypes', 'All')}
            </MenuItem>
            {state.issueTypeOptions.map((issueType) => (
              <MenuItem key={issueType} value={issueType}>
                {issueType}
              </MenuItem>
            ))}
          </TextField>
          <SimpleSearchBar
            value={state.search}
            onChange={state.onSearchChange}
            placeholder={t('pages.admin.appRequests.search', 'Search by requesting user')}
            data-testid="admin-app-requests-search"
          />
        </Box>
      </Box>

      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.appRequests.description',
          'Requests for an application or a project. Approving or rejecting one records your answer and notifies the person who asked; it does not itself configure the application.',
        )}{' '}
        {t(
          'pages.admin.appRequests.descriptionProject',
          'A request for a new project is approved here too: approving it creates the project, with the person who asked as its administrator.',
        )}
      </Typography>

      <AdminViewOnlyNotice />

      <Tabs
        value={state.statusFilter}
        onChange={(_event, next: AppRequestStatusFilter) => state.onStatusFilterChange(next)}
        sx={{ minHeight: '2.5rem' }}
      >
        {STATUS_TABS.map((filter) => (
          <Tab key={filter} value={filter} sx={TAB_SX} label={statusTabLabel(filter)} />
        ))}
      </Tabs>

      {state.isFetching ? <LinearProgress /> : null}

      {state.errorMessage !== '' ? (
        <Alert
          severity="error"
          onClose={state.onDismissError}
          data-testid="admin-app-requests-error"
        >
          {state.errorMessage}
        </Alert>
      ) : null}
      {state.savedMessage !== '' ? (
        <Alert
          severity="success"
          onClose={state.onDismissSaved}
          data-testid="admin-app-requests-saved"
        >
          {savedText(state.savedMessage)}
        </Alert>
      ) : null}

      {state.isError ? (
        <Alert severity="warning" data-testid="admin-app-requests-unavailable">
          {state.unavailableReason ??
            t('pages.admin.appRequests.error.loadAccess', 'Failed to load requests.')}
        </Alert>
      ) : (
        <Box sx={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, gap: 1 }}>
          <AppRequestsTable
            requests={state.rows}
            isLoading={state.isFetching}
            sortField={state.sortField}
            sortDirection={state.sortDirection}
            onSort={state.onSort}
            onApprove={state.onApprove}
            onOpenReject={state.onOpenReject}
            pendingIds={state.pendingIds}
          />

          <AdminPager
            offset={state.offset}
            pageSize={ADMIN_APP_REQUESTS_PAGE_SIZE}
            shown={state.rows.length}
            total={state.total}
            onOffset={state.onOffset}
            testId="admin-app-requests-pager"
          />
        </Box>
      )}

      <ApproveProjectRequestDialog
        request={state.approvingProject}
        onCancel={state.onCancelApproveProject}
        onConfirm={state.onConfirmApproveProject}
      />
      <RejectAppRequestDialog
        request={state.rejecting}
        onCancel={state.onCancelReject}
        onConfirm={state.onConfirmReject}
      />
    </DrawerPage>
  );
}
