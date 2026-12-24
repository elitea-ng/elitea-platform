/**
 * The two gates in front of the lifecycle menu's write items (issues 3466 and
 * 3553), both read from the server's own answers.
 *
 *  1. **Permission.** Publish, Unpublish and Fork are mounted behind
 *     `models.applications.publish.post`, `…unpublish.post` and `…fork.post`
 *     (`internal/api/router.go`). A Viewer holds none of the first two, so the
 *     menu offers them to nobody who lacks them, as v1 did.
 *  2. **Platform policy.** `is_publish_blocked` and its whitelist, read from
 *     `platform_settings`: the same rows `POST /publish/...` enforces before it
 *     reads the body. The skill side reads its own pair the same way
 *     (`features/skills/model/useSkillPublishing.ts`).
 *
 * Unlike the skill policy there is no public-project exemption here: the agent
 * publish handler applies the guardrail to every project
 * (`publishGuardrailState.allows`), so exempting one in the UI would offer a
 * control that answers 403.
 *
 * Fork is read from the SOURCE project's list, on purpose: a fork is a copy
 * of what the caller may act on here, and v1 withholds it from a Viewer of the
 * source project the same way. The server checks the same string against the
 * TARGET project (`POST /fork/prompt_lib/{target}`), so a caller who holds it
 * here but not in the target still gets the server's refusal for that target.
 *
 * Fork is read from the SOURCE project's list, on purpose: a fork is a copy
 * of what the caller may act on here, and v1 withholds it from a Viewer of the
 * source project the same way. The server checks the same string against the
 * TARGET project (`POST /fork/prompt_lib/{target}`), so a caller who holds it
 * here but not in the target still gets the server's refusal for that target.
 *
 * Nothing here replaces the server's enforcement. A hidden or disabled item is
 * presentation; the routes refuse on their own.
 */
import { useMemo } from 'react';

import { useGetPlatformSettings } from '@/shared/api/generated/admin/admin';
import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { sameId, type ProjectId } from '@elitea/client-core/ids';

export interface LifecycleGrants {
  readonly publish: boolean;
  readonly unpublish: boolean;
  readonly fork: boolean;
}

/** The unpublish route's string; `shared/lib/permissions.ts` declares no constant because nothing else reads it. */
const UNPUBLISH_PERMISSION = 'models.applications.unpublish.post';

export function useLifecycleGrants(projectId: string | undefined): LifecycleGrants {
  const query = usePermissionList(projectId ?? '', { query: { enabled: projectId !== undefined } });
  return useMemo(() => {
    // `eliteaFetch` throws instead of resolving with the error envelope, so the declared union never reaches here.
    const list = query.data?.data as Permission[] | undefined;
    const granted = new Set((list ?? []).filter((entry) => entry.enabled).map((entry) => entry.name));
    return {
      publish: granted.has(PERMISSIONS.applications.publish),
      unpublish: granted.has(UNPUBLISH_PERMISSION),
      fork: granted.has(PERMISSIONS.applications.fork),
    };
  }, [query.data]);
}

/**
 * Whether the platform refuses agent publishes from THIS project: `open`,
 * `blocked`, or `pending` while `platform_settings` has not answered.
 *
 * An empty whitelist while blocked means nobody may publish, not "no
 * restrictions": the server reads it that way, and reading it the other way
 * would invert the control the moment an operator first switches it on.
 *
 * `pending` keeps a click in the loading window from opening the wizard into
 * a 403. A FAILED read is `open`: an outage of this read must not freeze
 * publishing, and the server still enforces the block.
 */
export type AgentPublishPolicy = 'open' | 'blocked' | 'pending';

export function useAgentPublishPolicy(projectId: string | undefined): AgentPublishPolicy {
  // `platform_settings` is mounted without a project id; the whitelist is tested against this one.
  const settings = useGetPlatformSettings();
  return useMemo(() => {
    if (settings.isPending) return 'pending';
    const values = settings.data?.data as
      | {
          readonly is_publish_blocked?: boolean;
          readonly publish_whitelist_project_ids?: readonly ProjectId[];
        }
      | undefined;
    if (values?.is_publish_blocked !== true) return 'open';
    const whitelist = values.publish_whitelist_project_ids ?? [];
    return whitelist.some((id) => sameId(id, projectId)) ? 'open' : 'blocked';
  }, [settings.data, settings.isPending, projectId]);
}
