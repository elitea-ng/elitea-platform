/**
 * The per-user activity drawer (Console › Users → the row's activity control).
 *
 * Reference: `frontends/admin_ui/frontend/src/pages/UsersPage/UserActivityDrawer.jsx`
 * (read-only).
 *
 * ## Why this exists now and did not before
 *
 * The Users port shipped this control DISABLED, because at the time elitea-main
 * served no audit endpoints at all. A14's Audit Trail port then gave the
 * service the real ones (`services/elitea-main/internal/api/v2/eliteacore/audit.go`),
 * and all four accept `user_id` as a bound filter — see `conditions()` in
 * `audit_query.go`. So the data was there and only the VIEW was missing. This
 * is that view; the control is live and the tooltip that explained its absence
 * is gone.
 *
 * ## It is the project drawer with a different pin
 *
 * Filter bar and results block come from `./AuditDrawerParts`, the heatmap from
 * `./AuditHeatmap`, the state from `./useUserActivityDrawer` — all shared with
 * `./ProjectActivityDrawer`. What is local is the heading and the absence of a
 * per-member strip, which has no meaning for a single person. The panel, its
 * header and its body are the shared `ResizableDrawer` (ADR-0062 decision 4).
 *
 * ## What it covers, said on screen
 *
 * The audit middleware records administrative mutations and refused requests
 * on administrative surfaces, not chats, agent runs or model calls. For an
 * ordinary user the drawer is therefore usually empty, and an empty table
 * reads as "this person did nothing". The first line of the body says what
 * it covers and links to the page that says what it does not (ADR-0058
 * E10.4a). The search placeholder names exactly the fields the server
 * searches.
 *
 * Above the rows, the activity summary strip (ADR-0058 E10.4b,
 * `./UserActivitySummaryStrip`) shows what an ordinary user does use: their
 * model calls and the runs that called a model, per day of the same window,
 * with a link to Analytics › Users.
 *
 * ## One thing the traces view means here, and does not on the page
 *
 * With `user_id` pinned, the TRACES listing returns every trace containing at
 * least one span by this user — the server filters spans and then groups by
 * `trace_id`. A trace can therefore carry spans by somebody else (a shared
 * agent run). That is the reference's behaviour too, and the Spans tab is the
 * strictly per-user view for anyone who needs it.
 */
import RefreshOutlinedIcon from '@mui/icons-material/RefreshOutlined';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Link from '@mui/material/Link';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { docsLink } from '@/shared/brand';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '@/shared/ui/ResizableDrawer';

import { AuditDrawerFilters, AuditDrawerResults } from './AuditDrawerParts';
import { AuditHeatmap } from './AuditHeatmap';
import type { AdminUserRow } from './api/adminUsersApi';
import { UserActivitySummaryStrip } from './UserActivitySummaryStrip';
import { useUserActivityDrawer } from './useUserActivityDrawer';

/** Users and roles › User activity: what the drawer covers and what it does not. */
const USER_ACTIVITY_DOCS_PATH = 'console/users-and-roles#user-activity';

// The results take the height that is left and scroll inside it. This is the
// flex column `AuditDrawerResults` was a direct child of before: it renders a
// fragment, the tabs and then a `flex: 1; minHeight: 0` box with the table,
// so that box still fills this one and scrolls inside it. The gap is the
// 0.75rem the old column had between the tabs and the table. `minHeight` is a
// size, not spacing (check 10 counts margin, padding and gap only): it keeps
// rows readable in a short window (a 200% zoom), where the body scrolls
// instead of the table shrinking to nothing.
const resultsSx = {
  display: 'flex',
  flexDirection: 'column',
  gap: 1.5,
  flex: 1,
  minHeight: '20rem',
} as const;

export interface UserActivityDrawerProps {
  /** The user to describe, or `null` when the drawer is closed. */
  readonly user: AdminUserRow | null;
  readonly onClose: () => void;
}

export function UserActivityDrawer({ user, onClose }: UserActivityDrawerProps) {
  return (
    <ResizableDrawer
      open={user !== null}
      onClose={onClose}
      width={{ xs: '100%', md: '75vw' }}
      modal
      aria-label={t('pages.admin.users.activity.heading', 'User activity')}
    >
      {/*
        Keyed on the user id, for the same reason the project drawer is keyed on
        the project: every piece of drawer state is rebuilt per subject, so
        opening user B never shows them through user A's range, sort or
        drill-down. The reference reset some of those on close and leaked the
        rest.
      */}
      {user !== null ? <UserActivityContent key={user.id} user={user} onClose={onClose} /> : null}
    </ResizableDrawer>
  );
}

function UserActivityContent({
  user,
  onClose,
}: {
  readonly user: AdminUserRow;
  readonly onClose: () => void;
}) {
  const state = useUserActivityDrawer(user.id);

  return (
    <>
      {/*
        Name OR email, never both padded together: system users have an
        email and an empty name, and `"  (ID: 7)"` is what the reference
        rendered for them.
      */}
      <ResizableDrawerHeader
        title={t('pages.admin.users.activity.heading', 'User activity')}
        subtitle={<ShortIds text={`${user.name || user.email} (ID: ${user.id})`} />}
        actions={
          <Tooltip title={t('pages.admin.users.activity.refresh', 'Refresh')}>
            <IconButton
              color="tertiary"
              onClick={state.onRefresh}
              aria-label={t('pages.admin.users.activity.refresh', 'Refresh')}
            >
              <RefreshOutlinedIcon fontSize="small" />
            </IconButton>
          </Tooltip>
        }
        onClose={onClose}
      />

      <ResizableDrawerBody>
        <ActivityScope />

        <UserActivitySummaryStrip
          userId={user.id}
          dateFrom={state.appliedRange.dateFrom}
          dateTo={state.appliedRange.dateTo}
        />

        <AuditDrawerFilters
          state={state}
          searchPlaceholder={t('pages.admin.users.activity.searchFields', 'Search action, entity, route, email')}
          searchTestId="user-activity-search"
        />

        <AuditHeatmap
          heatmap={state.heatmap}
          isFetching={state.isHeatmapFetching}
          viewMode={state.viewMode}
          onCellSelect={state.onCellSelect}
        />

        <Box sx={resultsSx}>
          <AuditDrawerResults
            state={state}
            errorMessage={t('pages.admin.users.activity.loadError', 'Failed to load this user’s activity.')}
          />
        </Box>
      </ResizableDrawerBody>
    </>
  );
}

/** The drawer's scope, with a link to what it does and does not cover. */
function ActivityScope() {
  return (
    <Typography variant="bodySmall" color="role.textMuted" data-testid="user-activity-scope">
      {t('pages.admin.users.activity.scope', 'Administrative and security-relevant actions by this user.')}{' '}
      <Link href={docsLink(USER_ACTIVITY_DOCS_PATH)} target="_blank" rel="noopener noreferrer">
        {t('pages.admin.users.activity.scopeLink', 'What this covers')}
      </Link>
    </Typography>
  );
}
