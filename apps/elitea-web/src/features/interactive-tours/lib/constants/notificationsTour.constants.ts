/**
 * Port of `apps/elitea-ui/src/[fsd]/features/interactive-tours/lib/constants/notificationsTour.constants.js`
 */

import type { TourStep } from '../types';

import { SIDEBAR_TOUR_TARGETS } from './sidebarTourTargets.constants';
import { NOTIFICATIONS_TOUR_TARGETS } from './notificationsTourTargets.constants';

export const NOTIFICATIONS_TOUR_ID = 'notifications';

export const NOTIFICATIONS_TOUR_COMPLETION = {
  keepExploring: [] as Array<{ label: string; tourId: string; path?: string }>,
};

export const notificationsTourSteps: TourStep[] = [
  {
    id: 'what-is-notifications',
    target: NOTIFICATIONS_TOUR_TARGETS.page,
    placement: 'center',
    title: 'What are notifications?',
    content: `Notifications keep you informed about platform events — finished runs, approvals, mentions, indexing results, expiring tokens, security signals, and more. They arrive in real time; a dot on the bell signals unread items.`,
  },
  {
    id: 'quick-panel',
    target: SIDEBAR_TOUR_TARGETS.notifications,
    placement: 'right',
    title: 'The bell',
    content: `Click the **Notifications** bell in the sidebar header to open a panel with your latest notifications. Each row has a title, a short line, a severity word and the time. Equal events are one row, for example **4 times · last 27 minutes ago**.

The link at the end of a row, such as **Open the conversation**, is always visible, and the whole row opens it. The panel does not mark anything read when opened. Use **Mark as read** on a row or **Mark all as read** in the header. **See all notifications** opens the full page.`,
  },
  {
    id: 'notification-center-page',
    target: NOTIFICATIONS_TOUR_TARGETS.toolbar,
    placement: 'bottom',
    title: 'The Notifications page',
    content: `The Notifications page shows everything, read and unread, grouped by day:

- **All / Unread** — switch the list
- **Kind** — narrow to security, agents and runs, conversations, account or data
- **Search** — filter by words in the message
- **Select rows** — mark them read or unread, or delete them in one action

The page lists your notifications from every project and the platform, whichever project is selected.`,
  },
];
