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
 * The logic is `LinkProject.tsx`'s; this file brings the page's own texts.
 */
import { t } from '@/shared/i18n';
import { shortId } from '@/shared/ui/IdText';

import { LinkProjectAlert, useLinkProject } from './LinkProject';
import type { LinkProjectNoticeProps, LinkProjectState } from './LinkProject';

export function useSecretsLinkProject(linkProjectId: string): LinkProjectState {
  return useLinkProject(linkProjectId, (id) => t('entities.secret.link.unknownProject', 'project {{id}}', { id: shortId(id) }));
}

export function SecretsLinkProjectNotice({ linkProjectName, selectedProjectName, onSwitch, onDismiss }: LinkProjectNoticeProps): React.ReactElement {
  return (
    <LinkProjectAlert
      message={t(
        'entities.secret.link.mismatch',
        'This link is for {{linkProject}}, but {{selectedProject}} is selected. Switch to {{linkProject}} to enter the secret there; nothing can be saved from this link until you switch or dismiss it.',
        { linkProject: linkProjectName, selectedProject: selectedProjectName },
      )}
      switchLabel={t('entities.secret.link.switch', 'Switch to {{project}}', { project: linkProjectName })}
      dismissLabel={t('entities.secret.link.dismiss', 'Dismiss link')}
      onSwitch={onSwitch}
      onDismiss={onDismiss}
    />
  );
}
