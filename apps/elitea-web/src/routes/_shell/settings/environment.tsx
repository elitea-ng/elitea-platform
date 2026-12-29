/** `/settings/environment` — moved to the console's Platform texts page. */
import { createFileRoute } from '@tanstack/react-router';

import { PlatformTextsMoved } from './PlatformTextsMoved';

export const Route = createFileRoute('/_shell/settings/environment')({
  component: PlatformTextsMoved,
});
