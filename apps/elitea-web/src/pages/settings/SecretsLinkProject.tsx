/**
 * The project a secure-entry link was made for (#3798).
 *
 * The MCP secret tools answer with `/settings/secrets?…&project_id=ID`: the
 * project the secret belongs to. This page works on the project SELECTED in
 * the app, so a link opened while another project is selected would save the
 * secret in the wrong vault. While the two differ, the page names both, offers
 * the project selector's own switch (when the link's project is one of the
 * caller's), and opens no pre-filled row, so there is nothing to save, until
 * the person switches or dismisses the link (which clears the pre-fill).
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';

import { t } from '@/shared/i18n';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { useSelectedProject } from '@/widgets/app-shell';
import { useProjectOptions } from '@/widgets/sidebar';
import { shortId } from '@/shared/ui/IdText';

interface SecretsLinkProject {
  /** The link names a project other than the selected one and was not dismissed. */
  readonly mismatch: boolean;
  /** The person dismissed the link: its pre-fill no longer applies. */
  readonly dismissed: boolean;
  readonly notice: SecretsLinkProjectNoticeProps;
}

interface SecretsLinkProjectNoticeProps {
  readonly linkProjectName: string;
  readonly selectedProjectName: string;
  /** The selector's switch to the link's project; null when it is not one of the caller's. */
  readonly onSwitch: (() => void) | null;
  readonly onDismiss: () => void;
}

export function useSecretsLinkProject(linkProjectId: string): SecretsLinkProject {
  const { project, selectProject } = useSelectedProject();
  const { projects } = useProjectOptions(usePublicProjectId());
  const [dismissed, setDismissed] = useState(false);

  const linkProject = projects.find((candidate) => String(candidate.id) === linkProjectId);
  // No selection yet (the store hydrates after mount) is pending, not a mismatch.
  const mismatch = !dismissed && linkProjectId !== '' && project !== null && project.id !== linkProjectId;
  const canSwitch = linkProject !== undefined && !linkProject.suspended;

  return {
    mismatch,
    dismissed,
    notice: {
      linkProjectName:
        linkProject?.name ?? t('entities.secret.link.unknownProject', 'project {{id}}', { id: shortId(linkProjectId) }),
      selectedProjectName: project?.name ?? '',
      onSwitch: canSwitch ? () => selectProject(String(linkProject.id), linkProject.name) : null,
      onDismiss: () => setDismissed(true),
    },
  };
}

export function SecretsLinkProjectNotice({
  linkProjectName,
  selectedProjectName,
  onSwitch,
  onDismiss,
}: SecretsLinkProjectNoticeProps): React.ReactElement {
  return (
    <Alert
      severity="warning"
      sx={{ mx: 3, mb: 2 }}
      action={
        <>
          {onSwitch ? (
            <Button color="inherit" size="small" onClick={onSwitch}>
              {t('entities.secret.link.switch', 'Switch to {{project}}', { project: linkProjectName })}
            </Button>
          ) : null}
          <Button color="inherit" size="small" onClick={onDismiss}>
            {t('entities.secret.link.dismiss', 'Dismiss link')}
          </Button>
        </>
      }
    >
      {t(
        'entities.secret.link.mismatch',
        'This link is for {{linkProject}}, but {{selectedProject}} is selected. Switch to {{linkProject}} to enter the secret there; nothing can be saved from this link until you switch or dismiss it.',
        { linkProject: linkProjectName, selectedProject: selectedProjectName },
      )}
    </Alert>
  );
}
