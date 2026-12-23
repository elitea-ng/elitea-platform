import { useMemo } from 'react';

import { useNavigate, useRouter, useRouterState, useSearch } from '@tanstack/react-router';

import { SearchParams } from '@/shared/lib/params';
import type { AgentId, SkillId } from '@elitea/client-core/ids';

interface SkillNav {
  readonly createNew: () => void;
  readonly openInNewTab: (skillId: SkillId) => void;
  /** `?newSkillId=` New Skill came back with, for the Skills section to attach. */
  readonly returnedSkillId: SkillId | undefined;
  /** Drops `newSkillId` from the address once the section has handled it. */
  readonly clearReturnedSkill: () => void;
}

const NEW_SKILL_ID_PARAM = 'newSkillId';

/** A positive integer id, or undefined. A route without a `text()` schema hands a numeric id over as a number. */
function readSkillId(raw: unknown): number | undefined {
  const id = typeof raw === 'string' || typeof raw === 'number' ? Number(raw) : Number.NaN;
  return Number.isInteger(id) && id > 0 ? id : undefined;
}

/**
 * The agent editor's two ways out to a skill.
 *
 * "Create new" in the picker opens New Skill in the SAME tab (issue 3480, the
 * v1 flow): it carries this editor's address as `return_url` and the agent as
 * `source_application_id`, and Save comes back with `?newSkillId=` for the
 * Skills section to attach. Leaving with unsaved edits goes through the
 * editor's own unsaved-changes prompt, which guards every in-app navigation.
 *
 * `returnedSkillId`/`clearReturnedSkill` are the inbound half: the page
 * reads the param, the Skills section attaches it and the page drops it.
 *
 * A skill row's open icon still opens the skill in a NEW tab. That URL goes
 * through the router's own href helper, so the deployment's base path (or a
 * hash history) is honoured (issue 3389).
 */
export function useSkillNav(applicationId: AgentId | undefined): SkillNav {
  const router = useRouter();
  const navigate = useNavigate();
  const currentHref = useRouterState({ select: (routerState) => routerState.location.href });
  const search = useSearch({ strict: false }) as Readonly<Record<string, unknown>>;
  const returnedSkillId = readSkillId(search[NEW_SKILL_ID_PARAM]);
  return useMemo(() => {
    const openInTab = (location: ReturnType<typeof router.buildLocation>): void => {
      // `publicHref` carries the router's base path; `href` is the in-router path (issue 3389).
      const href = router.history.createHref(location.publicHref);
      window.open(new URL(href, window.location.origin).toString(), '_blank', 'noopener,noreferrer');
    };
    return {
      createNew: () =>
        void navigate({
          to: '/skills/create',
          search: {
            [SearchParams.ReturnUrl]: currentHref,
            ...(applicationId === undefined ? {} : { [SearchParams.SourceApplicationId]: String(applicationId) }),
          },
        }),
      // The detail route's `$tab` segment is required (`/skills/$tab/$skillId`); `all` is the list every skill is in.
      openInNewTab: (skillId: SkillId) =>
        openInTab(
          router.buildLocation({ to: '/skills/$tab/$skillId', params: { tab: 'all', skillId: String(skillId) } }),
        ),
      returnedSkillId,
      clearReturnedSkill: () =>
        void navigate({
          to: '.',
          search: (prev: Record<string, unknown>) => {
            const next = { ...prev };
            delete next[NEW_SKILL_ID_PARAM];
            delete next[SearchParams.ReturnUrl];
            delete next[SearchParams.SourceApplicationId];
            return next;
          },
          replace: true,
        }),
    };
  }, [router, navigate, currentHref, applicationId, returnedSkillId]);
}
