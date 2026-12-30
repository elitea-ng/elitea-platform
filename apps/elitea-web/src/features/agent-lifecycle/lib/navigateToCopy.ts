import { buildEntityShareLink, getLifecycleBasename, type LifecycleEntity } from './shareLink';

/**
 * The link to the copy that a fork made. The copy lives in another project,
 * and the project segment of the link selects it.
 */
export function copyLink(projectId: string, entity: LifecycleEntity, copyId: string): string {
  return buildEntityShareLink({
    origin: window.location.origin,
    basename: getLifecycleBasename(),
    projectId,
    entity,
    tab: 'all',
    entityId: copyId,
  });
}

/** Opens the link with a full navigation. A function of its own so that a test can see the link without leaving the page. */
export function navigateToCopy(link: string): void {
  window.location.assign(link);
}
