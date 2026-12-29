/**
 * `/settings/inbound-webhooks` is an old address, kept for good: stored links, the docs
 * and the pushed notifications name it. It redirects to its new page (`routes/-lib/settingsRedirect.ts`) and carries the query and the hash along. No screen is loaded.
 */
import { createFileRoute } from '@tanstack/react-router';

import { settingsRedirect } from '@/routes/-lib/settingsRedirect';
import { pickParams } from '@/routes/-search/params';

export const Route = createFileRoute('/_shell/settings/inbound-webhooks')({
  validateSearch: pickParams('tab'),
  beforeLoad: ({ search, location }) => settingsRedirect('inbound-webhooks', search, location.hash),
});
