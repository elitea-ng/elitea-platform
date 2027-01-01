/**
 * Settings › General › "Auto-discovery in chats": the project's own switch
 * (ADR-0080). Reads and writes `/elitea_core/project_chat_discovery/prompt_lib/{id}`:
 * any member reads it, `models.project_settings.edit` writes it, which the page
 * passes in as `canEdit` (presentation only; the server gates the write).
 *
 * A project that never saved a value is on. Off takes effect for the next turn
 * of every chat in the project, and for a turn already running: its search
 * finds nothing and it starts nothing new, while what it already started goes on.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import Typography from '@mui/material/Typography';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { memo, useCallback } from 'react';

import type { ProjectChatDiscovery } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import {
  getGetProjectChatDiscoveryQueryKey,
  setProjectChatDiscovery,
  useGetProjectChatDiscovery,
} from '@/shared/api/generated/settings/settings';
import { getGetRuntimeCapabilitiesQueryKey } from '@/shared/api/generated/toolkits/toolkits';
import { useRuntimeCapabilities } from '@/shared/api/runtimeCapabilities';
import { parseObjectId } from '@elitea/client-core/ids';
import { i18n, t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import catalogue from '../i18n/en.chatDiscoverySwitch.json';

// These strings ride with the chunk of the page that renders the switch, not
// the initial catalogue (bundle budget; scripts/i18n-backfill.mjs,
// ROUTE_CATALOGUES). Deep merge, no overwrite.
i18n.addResourceBundle('en', 'translation', catalogue, true, false);

export interface ProjectChatDiscoverySectionProps {
  readonly projectId: string;
  readonly canEdit: boolean;
}

function describeError(error: unknown): string {
  const status = error instanceof EliteaApiError && 'status' in error.failure ? error.failure.status : 0;
  switch (status) {
    case 403:
      return t('features.chatDiscoverySwitch.error.forbidden', 'You do not have permission to change this setting.');
    case 404:
      return t('features.chatDiscoverySwitch.error.notFound', 'This project no longer exists.');
    default:
      return t('features.chatDiscoverySwitch.error.generic', 'Could not read or save the Auto-discovery setting.');
  }
}

export const ProjectChatDiscoverySection = memo(function ProjectChatDiscoverySection({
  projectId,
  canEdit,
}: ProjectChatDiscoverySectionProps) {
  const queryClient = useQueryClient();
  const query = useGetProjectChatDiscovery(projectId, { query: { enabled: projectId !== '' } });
  const state = query.data?.data as ProjectChatDiscovery | undefined;
  // An administrator who ended Auto-discovery for the installation: the project's own value cannot turn it back on.
  const platformForbidden = useRuntimeCapabilities(parseObjectId(projectId) ?? undefined)?.chat_discovery?.reason === 'platform_forbidden';
  const mutation = useMutation({
    mutationFn: (enabled: boolean) => setProjectChatDiscovery(projectId, { enabled }),
    onSuccess: (response) => {
      queryClient.setQueryData(getGetProjectChatDiscoveryQueryKey(projectId), response);
      // The chat's Orchestrator button follows the capabilities answer of this project: read it again now, not at its next refetch.
      void queryClient.invalidateQueries({ queryKey: getGetRuntimeCapabilitiesQueryKey({ project_id: projectId }) });
    },
    // Show the server's state again after a refused write.
    onError: () => {
      void queryClient.invalidateQueries({ queryKey: getGetProjectChatDiscoveryQueryKey(projectId) });
    },
  });
  const { mutate } = mutation;
  const onChange = useCallback((event: React.ChangeEvent<HTMLInputElement>) => mutate(event.target.checked), [mutate]);

  const failure = mutation.error ?? query.error;
  if (!state) {
    return failure ? (
      <Alert severity="error">{describeError(failure)}</Alert>
    ) : (
      <CircularProgress size={20} aria-label={t('features.chatDiscoverySwitch.loading', 'Loading')} />
    );
  }

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="chat-discovery-switch">
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 2 }}>
        <Typography variant="bodySmall">
          {t(
            'features.chatDiscoverySwitch.description',
            'When on, a chat in this project can search its agents, pipelines, toolkits and skills and use what it finds. When off, chats here answer as a plain model chat. A running answer finds and starts nothing new; what it already started goes on.',
          )}
        </Typography>
        <BaseSwitch
          checked={state.enabled}
          onChange={onChange}
          disabled={!canEdit || platformForbidden || mutation.isPending}
          aria-label={t('features.chatDiscoverySwitch.label', 'Allow Auto-discovery in this project')}
        />
      </Box>
      <Notices platformForbidden={platformForbidden} canEdit={canEdit} failure={failure} />
    </Box>
  );
});

function Notices({ platformForbidden, canEdit, failure }: { readonly platformForbidden: boolean; readonly canEdit: boolean; readonly failure: unknown }) {
  return (
    <>
      {platformForbidden ? (
        <Alert severity="info">
          {t(
            'features.chatDiscoverySwitch.platformForbidden',
            'An administrator switched Auto-discovery off for the whole installation, so it is off in every project.',
          )}
        </Alert>
      ) : null}
      {canEdit ? null : (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t('features.chatDiscoverySwitch.readOnly', 'Only a project admin can change this.')}
        </Typography>
      )}
      {failure ? <Alert severity="error">{describeError(failure)}</Alert> : null}
    </>
  );
}
