/**
 * Settings › General › "Security signal excerpts": the project's excerpt
 * switch of the security signal export (ADR-0058 decision 7, story E7.2a).
 *
 * Reads and writes `/elitea_core/security_content/prompt_lib/{id}`. Both
 * routes need `models.project_settings.edit`, so the page renders this
 * section only for the project admin. The switch is off by default.
 *
 * An excerpt is a two-party control: the platform administrator sets the
 * ceiling and the sink level, and the project administrator sets this
 * switch. With one administrator, the two parties are one person. While
 * the platform ceiling does not allow an excerpt, the switch has no effect:
 * the section says so and does not let the admin turn it on (turning it off
 * stays possible). The server refuses it too (409), for a ceiling lowered
 * after the page loaded.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import Typography from '@mui/material/Typography';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { memo, useCallback } from 'react';

import type { ProjectSecurityContent } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import {
  getGetProjectSecurityContentQueryKey,
  setProjectSecurityContent,
  useGetProjectSecurityContent,
} from '@/shared/api/generated/settings/settings';
import { i18n, t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import catalogue from '../i18n/en.excerptSwitch.json';

// These strings ride with the chunk of the page that renders the switch, not
// the initial catalogue (bundle budget; scripts/i18n-backfill.mjs,
// ROUTE_CATALOGUES). Deep merge, no overwrite.
i18n.addResourceBundle('en', 'translation', catalogue, true, false);

export interface ProjectExcerptSectionProps {
  readonly projectId: string;
}

function describeError(error: unknown): string {
  const status = error instanceof EliteaApiError && 'status' in error.failure ? error.failure.status : 0;
  if (status === 403) {
    return t('features.excerptSwitch.error.forbidden', 'You do not have permission to change this setting.');
  }
  if (status === 409) {
    return t(
      'features.excerptSwitch.error.unavailable',
      'The platform does not allow excerpts now, so the switch cannot be turned on.',
    );
  }
  return t('features.excerptSwitch.error.generic', 'Could not read or save the excerpt setting.');
}

export const ProjectExcerptSection = memo(function ProjectExcerptSection({ projectId }: ProjectExcerptSectionProps) {
  const queryClient = useQueryClient();
  const query = useGetProjectSecurityContent(projectId, { query: { enabled: projectId !== '' } });
  const state = query.data?.data as ProjectSecurityContent | undefined;
  const mutation = useMutation({
    mutationFn: (enabled: boolean) => setProjectSecurityContent(projectId, { excerpt_enabled: enabled }),
    onSuccess: (response) => {
      queryClient.setQueryData(getGetProjectSecurityContentQueryKey(projectId), response);
    },
    // A refusal (409: the ceiling was lowered after the page loaded) shows
    // the server's state again.
    onError: () => {
      void queryClient.invalidateQueries({ queryKey: getGetProjectSecurityContentQueryKey(projectId) });
    },
  });
  const { mutate } = mutation;
  const onChange = useCallback(
    (event: React.ChangeEvent<HTMLInputElement>) => mutate(event.target.checked),
    [mutate],
  );

  const failure = mutation.error ?? query.error;
  if (!state) {
    return failure ? (
      <Alert severity="error">{describeError(failure)}</Alert>
    ) : (
      <CircularProgress size={20} aria-label={t('features.excerptSwitch.loading', 'Loading')} />
    );
  }

  // Off and not available: turning it on would have no effect.
  const locked = mutation.isPending || (!state.excerpt_available && !state.excerpt_enabled);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="excerpt-switch">
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 2 }}>
        <Typography variant="bodySmall">
          {t(
            'features.excerptSwitch.description',
            'Lets the security signal export send a short, redacted excerpt of the step content for this project. The platform administrator must also allow excerpts. With one administrator, this is the same person.',
          )}
        </Typography>
        <BaseSwitch
          checked={state.excerpt_enabled}
          onChange={onChange}
          disabled={locked}
          aria-label={t('features.excerptSwitch.label', 'Send excerpts for this project')}
        />
      </Box>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t(
          'features.excerptSwitch.audit',
          'Each change is recorded in the security audit trail. Turning it on also raises a security signal.',
        )}
      </Typography>
      {state.excerpt_available ? null : (
        <Alert severity="info">
          {t(
            'features.excerptSwitch.unavailable',
            'The platform does not allow excerpts now, so this switch has no effect. A platform administrator can change the content level ceiling.',
          )}
        </Alert>
      )}
      {failure ? <Alert severity="error">{describeError(failure)}</Alert> : null}
    </Box>
  );
});
