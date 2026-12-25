/**
 * Skills routes: the redirect of a skill id written where the tab belongs. The
 * former public-project redirect guard (`SkillsGuard`, PERM-058) was removed;
 * access is governed by backend RBAC (`models.applications.skills.list` and the
 * skills route checks).
 */
import { isObjectId } from '@elitea/client-core/ids';
import { redirect } from '@tanstack/react-router';

/**
 * `/skills/<id>` with a GUID where the tab belongs (#3695): the link a
 * chat's Skills Builder wrote before it named the tab. A Skills tab is a word
 * (`all`), never a number, so a GUID there is a skill id: send it to that
 * skill's editor rather than reading the id as a tab and showing the list.
 */
export function skillsLegacyIdRedirect(tab: string): void {
  if (isObjectId(tab)) {
    // `search: true` keeps the link's query (`return_url`, `view`, ...).
    redirect({
      to: '/skills/$tab/$skillId',
      params: { tab: 'all', skillId: tab },
      search: true,
      replace: true,
      throw: true,
    });
  }
}
