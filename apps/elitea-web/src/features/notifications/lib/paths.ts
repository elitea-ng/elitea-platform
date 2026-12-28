/**
 * The one place the notifications page address is written in the web app.
 * The page used to live at `/settings/notifications`; that address
 * redirects here for good (`routes/_shell/settings/notifications.tsx`),
 * because the server still stores it in push payloads and bell links
 * (`SecuritySignalLinkBase` in elitea-main's webpush dispatcher). The push
 * worker (`entries/push-sw/pushWorker.ts`, a separate bundle) keeps its own
 * copy of both.
 */
export const NOTIFICATIONS_PAGE_PATH = '/notifications';
