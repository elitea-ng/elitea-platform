/**
 * Skills routes: the redirect of a skill id written where the tab belongs. The public-project check
 * that used to sit here (SkillsGuard, PERM-058) is
 * `routes/-ui/PublicProjectGuards.tsx`'s `SkillsPublicProjectGuard`, so it
 * reads the server's public project like every other check.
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
