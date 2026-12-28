/**
 * The old Settings addresses of Environment and Service Prompts.
 *
 * Both moved to the management console (Platform texts). A person who holds
 * `platform.texts.view` there is sent on; anyone else is told where the
 * texts went and who can change them, with a way back to Settings.
 * Presentation only: the console and the server check the permission again.
 */
import { useEffect } from 'react';

import { useNavigate } from '@tanstack/react-router';
import { useQuery } from '@tanstack/react-query';

import Button from '@mui/material/Button';

import { CONSOLE_BASE_PATH } from '@/shared/config/consoleBase';
import { getAdministrationPermissionListQueryKey, getAdministrationPermissionListUrl } from '@/shared/api/generated/auth/auth';
import { eliteaFetch } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

import { DEFAULT_SETTINGS_TAB } from '@/shared/ui/settings/SettingsRedirect';

export const PLATFORM_TEXTS_VIEW_PERMISSION = 'platform.texts.view';
export const PLATFORM_TEXTS_CONSOLE_PATH = `${CONSOLE_BASE_PATH}/platform-texts`;

interface PermissionRow {
  readonly name?: string | null;
  readonly enabled?: boolean | null;
}

/** Whether the administration-mode list grants the permission. Anything but an array is "no". */
export function holdsPlatformTextsView(permissions: unknown): boolean {
  return (
    Array.isArray(permissions) &&
    permissions.some((row: PermissionRow | null) => row?.name === PLATFORM_TEXTS_VIEW_PERMISSION && row.enabled !== false)
  );
}

export function PlatformTextsMoved() {
  const navigate = useNavigate();
  const query = useQuery({
    queryKey: getAdministrationPermissionListQueryKey(),
    queryFn: ({ signal }) =>
      eliteaFetch<{ data: unknown }>(getAdministrationPermissionListUrl(), { method: 'GET', signal }, { background: true }),
    staleTime: 5 * 60_000,
    retry: false,
  });
  const settled = !query.isPending;
  const allowed = holdsPlatformTextsView(query.data?.data);

  useEffect(() => {
    if (settled && allowed) window.location.replace(PLATFORM_TEXTS_CONSOLE_PATH);
  }, [settled, allowed]);

  if (!settled || allowed) return null;
  return (
    <PageFrame>
      <PageHeader
        title={t('routes.settings.platformTextsMoved.title', 'This setting moved to the management console')}
        subtitle={t(
          'routes.settings.platformTextsMoved.body',
          'The AI instructions and display settings of the platform are now managed by administrators with the platform texts permission. Ask an administrator if you need a change.',
        )}
        actions={
          <Button variant="outlined" onClick={() => void navigate({ to: '/settings/$tab', params: { tab: DEFAULT_SETTINGS_TAB } })}>
            {t('routes.settings.platformTextsMoved.back', 'Back to Settings')}
          </Button>
        }
      />
    </PageFrame>
  );
}
