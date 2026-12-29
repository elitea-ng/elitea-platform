/**
 * The project a deep link was made for, shared by the pages that work on the
 * project SELECTED in the app (Secrets #3798, Security).
 *
 * A link such as `/settings/secrets?…&project_id=ID` or
 * `/settings/security?project_id=ID` names a project. While it differs from the
 * selected one, the page names both, offers the project selector's own switch
 * (when the link's project is one of the caller's), and holds back whatever
 * belongs to the selected project, until the person switches or dismisses the
 * link. A project the caller cannot open has no switch: the page says so.
 * Each page brings its own texts.
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';

import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { useSelectedProject } from '@/widgets/app-shell';
import { useProjectOptions } from '@/widgets/sidebar';

export interface LinkProjectNoticeProps {
  readonly linkProjectName: string;
  readonly selectedProjectName: string;
  /** The selector's switch to the link's project; null when it is not one of the caller's. */
  readonly onSwitch: (() => void) | null;
  readonly onDismiss: () => void;
}

export interface LinkProjectState {
  /** The link names a project other than the selected one and was not dismissed. */
  readonly mismatch: boolean;
  /** The person dismissed the link: its pre-fill no longer applies. */
  readonly dismissed: boolean;
  /** The project list has been read: "not one of the caller's" is then a fact, not a wait. */
  readonly projectsKnown: boolean;
  readonly notice: LinkProjectNoticeProps;
}

/** `unknownName` names a project that is not in the caller's list, from its id. */
export function useLinkProject(linkProjectId: string, unknownName: (id: string) => string): LinkProjectState {
  const { project, selectProject } = useSelectedProject();
  const { projects, isError } = useProjectOptions(usePublicProjectId());
  const [dismissed, setDismissed] = useState(false);

  const linkProject = projects.find((candidate) => String(candidate.id) === linkProjectId);
  // No selection yet (the store hydrates after mount) is pending, not a mismatch.
  const mismatch = !dismissed && linkProjectId !== '' && project !== null && project.id !== linkProjectId;
  const canSwitch = linkProject !== undefined && !linkProject.suspended;

  return {
    mismatch,
    dismissed,
    // The list is asked for once the public project is known, so "not loading" is not "loaded":
    // a caller always has a project, so a non-empty list is the read one.
    projectsKnown: projects.length > 0 || isError,
    notice: {
      linkProjectName: linkProject?.name ?? unknownName(linkProjectId),
      selectedProjectName: project?.name ?? '',
      onSwitch: canSwitch ? () => selectProject(String(linkProject.id), linkProject.name) : null,
      onDismiss: () => setDismissed(true),
    },
  };
}

interface LinkProjectAlertProps {
  readonly message: string;
  readonly switchLabel: string | null;
  readonly dismissLabel: string;
  readonly onSwitch: (() => void) | null;
  readonly onDismiss: () => void;
}

export function LinkProjectAlert({ message, switchLabel, dismissLabel, onSwitch, onDismiss }: LinkProjectAlertProps): React.ReactElement {
  return (
    <Alert
      severity="warning"
      sx={{ mx: 3, mb: 2 }}
      action={
        <>
          {onSwitch !== null && switchLabel !== null ? (
            <Button color="inherit" size="small" onClick={onSwitch}>
              {switchLabel}
            </Button>
          ) : null}
          <Button color="inherit" size="small" onClick={onDismiss}>
            {dismissLabel}
          </Button>
        </>
      }
    >
      {message}
    </Alert>
  );
}
