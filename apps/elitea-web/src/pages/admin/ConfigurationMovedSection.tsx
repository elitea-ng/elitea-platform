/**
 * The Configuration sections whose editor moved to a page of its own
 * (ADR-0059 decision 6, "the four identity and client editors leave the
 * Configuration page"; R3.6, issue 2537).
 *
 * The server still declares the `identity_providers`, `native_clients` and
 * `microsoft_apps` managed surfaces, so the sections keep their row in the
 * Configuration list. The row is a link to the page, and a section opened by
 * default shows a card that points there: one editor per surface, in one
 * place. The Configuration page mounts no editor for them (R4.9, issue 2623).
 *
 * E-mail and Branding moved the same way (#4201): their pages are the one
 * editor, and the Configuration rows are link cards.
 *
 * The LLM gateway editor (`llm_proxy`) moved the same way (R3.5a, issue
 * 2535): its tabs are the pages of Models and spend, and its row opens the
 * first of them. Model limits and rules and Service Descriptors point at their pages
 * the same way, by a `managed_surface` word the server declares.
 */
import { Link } from '@tanstack/react-router';

import { t } from '@/shared/i18n';

import { AdminLinkOutCard, type AdminLinkTarget } from './AdminLinkOutCard';
import { IDENTITY_PROVIDERS_MANAGED_SURFACE } from './api/adminIdentityProvidersApi';
import { EMAIL_MANAGED_SURFACE } from './api/adminEmailApi';
import { LLM_PROXY_MANAGED_SURFACE } from './api/adminLlmProxyApi';
import { MICROSOFT_APPS_MANAGED_SURFACE } from './api/adminMicrosoftAppsApi';
import { NATIVE_CLIENTS_MANAGED_SURFACE } from './api/adminNativeClientsApi';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminItemAccess, type AdminItemAccess } from './adminWriteAccess';
import { BREAK_GLASS_SECTION } from './useAdminConfigurationPage';

/**
 * The server's `managed_surface` words for the LLM governance and service
 * descriptor sections (`config_schemas.go`). Their pages are real pages of the
 * console, so the Configuration row links there instead of reading "Not
 * available here".
 */
const LLM_GOVERNANCE_MANAGED_SURFACE = 'llm_governance';
const SERVICE_DESCRIPTORS_MANAGED_SURFACE = 'service_descriptors';

type MovedPath = AdminLinkTarget;

const MOVED_SURFACES: Readonly<Record<string, MovedPath>> = {
  [LLM_PROXY_MANAGED_SURFACE]: '/models/providers',
  [IDENTITY_PROVIDERS_MANAGED_SURFACE]: '/identity-providers',
  [NATIVE_CLIENTS_MANAGED_SURFACE]: '/client-applications',
  [MICROSOFT_APPS_MANAGED_SURFACE]: '/client-applications',
  [LLM_GOVERNANCE_MANAGED_SURFACE]: '/governance',
  [SERVICE_DESCRIPTORS_MANAGED_SURFACE]: '/service-descriptors',
  [EMAIL_MANAGED_SURFACE]: '/email',
};

/**
 * Sections whose page is keyed on the section id: Branding declares no
 * `managed_surface`, because its section is live and a surface word would
 * read as withheld to a build that does not know it.
 */
const MOVED_SECTION_IDS: Readonly<Record<string, MovedPath>> = {
  branding: '/branding',
  // The break-glass policy form is on Security > Break-glass, its one home (#4200).
  [BREAK_GLASS_SECTION]: '/security/break-glass',
};

type Section = { readonly id?: string; readonly managed_surface?: string } | undefined;

/** The page a section moved to, when it moved. */
export function movedSectionPath(section: Section): MovedPath | undefined {
  const byId = section?.id === undefined ? undefined : MOVED_SECTION_IDS[section.id];
  if (byId !== undefined) return byId;
  const surface = section?.managed_surface;
  return surface === undefined ? undefined : MOVED_SURFACES[surface];
}

/** The console item that opens each page a section moved to. */
const MOVED_PAGE_ITEM: Readonly<Record<MovedPath, string>> = {
  '/identity-providers': ADMIN_ITEM.identityProviders,
  '/client-applications': ADMIN_ITEM.clientApplications,
  '/models/providers': ADMIN_ITEM.providersModels,
  '/governance': ADMIN_ITEM.llmGovernance,
  '/service-descriptors': ADMIN_ITEM.serviceDescriptors,
  '/email': ADMIN_ITEM.email,
  '/branding': ADMIN_ITEM.branding,
  '/security/break-glass': ADMIN_ITEM.breakGlass,
};

export function movedPageItem(path: MovedPath): string {
  return MOVED_PAGE_ITEM[path];
}

/**
 * Whether the caller's document opens the page a section moved to. Unknown
 * (still loading, or the document failed) reads as open: the page itself
 * then answers, and a failure never reads as no access.
 */
export function useMovedSectionReach(): (path: MovedPath | undefined) => boolean {
  const levels: Readonly<Record<MovedPath, AdminItemAccess | undefined>> = {
    '/identity-providers': useAdminItemAccess(ADMIN_ITEM.identityProviders),
    '/client-applications': useAdminItemAccess(ADMIN_ITEM.clientApplications),
    '/models/providers': useAdminItemAccess(ADMIN_ITEM.providersModels),
    '/governance': useAdminItemAccess(ADMIN_ITEM.llmGovernance),
    '/service-descriptors': useAdminItemAccess(ADMIN_ITEM.serviceDescriptors),
    '/email': useAdminItemAccess(ADMIN_ITEM.email),
    '/branding': useAdminItemAccess(ADMIN_ITEM.branding),
    '/security/break-glass': useAdminItemAccess(ADMIN_ITEM.breakGlass),
  };
  return (path) => path === undefined || levels[path] !== 'none';
}

export function movedPageNames(): Readonly<Record<MovedPath, string>> {
  return {
    '/identity-providers': t('pages.admin.nav.identityProviders', 'Identity providers'),
    '/models/providers': t('pages.admin.console.item.providers-models', 'Providers and models'),
    '/governance': t('pages.admin.nav.governance', 'Model limits and rules'),
    '/service-descriptors': t('pages.admin.nav.serviceDescriptors', 'Service Descriptors'),
    '/client-applications': t('pages.admin.nav.clientApplications', 'Client applications'),
    '/email': t('pages.admin.nav.email', 'E-mail'),
    '/branding': t('pages.admin.nav.branding', 'Branding'),
    '/security/break-glass': t('pages.admin.console.item.break-glass', 'Break-glass'),
  };
}

/** The card a moved section shows in place of its editor. */
export function ConfigurationMovedSection({ path }: { readonly path: MovedPath }) {
  const reaches = useMovedSectionReach();
  return <AdminLinkOutCard page={movedPageNames()[path]} to={path} reachable={reaches(path)} />;
}

/**
 * The props of a section's row in the Configuration list: a link to the page
 * a moved section went to when the caller's roles open it, otherwise the
 * row's own selection (which shows the card).
 */
export function movedSectionRow(
  path: MovedPath | undefined,
  onSelect: () => void,
  reaches: (path: MovedPath | undefined) => boolean,
): { readonly component: typeof Link; readonly to: string } | { readonly onClick: () => void } {
  return path === undefined || !reaches(path) ? { onClick: onSelect } : { component: Link, to: path };
}
