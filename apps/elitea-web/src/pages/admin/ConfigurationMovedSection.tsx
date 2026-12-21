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
 * The LLM gateway editor (`llm_proxy`) moved the same way (R3.5a, issue
 * 2535): its tabs are the pages of Models and spend, and its row opens the
 * first of them. The `break_glass` section moved the same way (issue 4200): its
 * form is on Security > Break-glass, and its row opens that page. LLM Governance and Service Descriptors point at their pages
 * the same way, by a `managed_surface` word the server declares.
 */
import { Link } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { IDENTITY_PROVIDERS_MANAGED_SURFACE } from './api/adminIdentityProvidersApi';
import { LLM_PROXY_MANAGED_SURFACE } from './api/adminLlmProxyApi';
import { MICROSOFT_APPS_MANAGED_SURFACE } from './api/adminMicrosoftAppsApi';
import { NATIVE_CLIENTS_MANAGED_SURFACE } from './api/adminNativeClientsApi';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminItemAccess } from './adminWriteAccess';
import { BREAK_GLASS_SECTION } from './useAdminConfigurationPage';

/**
 * The server's `managed_surface` words for the LLM governance and service
 * descriptor sections (`config_schemas.go`). Their pages are real pages of the
 * console, so the Configuration row links there instead of reading "Not
 * available here".
 */
const LLM_GOVERNANCE_MANAGED_SURFACE = 'llm_governance';
const SERVICE_DESCRIPTORS_MANAGED_SURFACE = 'service_descriptors';

type MovedPath =
  | '/identity-providers'
  | '/client-applications'
  | '/models/providers'
  | '/governance'
  | '/service-descriptors'
  | '/security/break-glass';

const MOVED_SURFACES: Readonly<Record<string, MovedPath>> = {
  [LLM_PROXY_MANAGED_SURFACE]: '/models/providers',
  [IDENTITY_PROVIDERS_MANAGED_SURFACE]: '/identity-providers',
  [NATIVE_CLIENTS_MANAGED_SURFACE]: '/client-applications',
  [MICROSOFT_APPS_MANAGED_SURFACE]: '/client-applications',
  [LLM_GOVERNANCE_MANAGED_SURFACE]: '/governance',
  [SERVICE_DESCRIPTORS_MANAGED_SURFACE]: '/service-descriptors',
};

type Section = { readonly id?: string; readonly managed_surface?: string } | undefined;

/**
 * The sections that moved by id: the break-glass policy declares no managed
 * surface, its rows are the generic form's, and the form now lives on the
 * Break-glass page (issue 4200), the one home of break-glass.
 */
const MOVED_SECTION_IDS: Readonly<Record<string, MovedPath>> = {
  [BREAK_GLASS_SECTION]: '/security/break-glass',
};

/** The page a section moved to, when it moved. */
export function movedSectionPath(section: Section): MovedPath | undefined {
  const byId = section?.id === undefined ? undefined : MOVED_SECTION_IDS[section.id];
  if (byId !== undefined) return byId;
  const surface = section?.managed_surface;
  return surface === undefined ? undefined : MOVED_SURFACES[surface];
}

const MOVED_ITEMS: Readonly<Record<MovedPath, string>> = {
  '/identity-providers': ADMIN_ITEM.identityProviders,
  '/client-applications': ADMIN_ITEM.clientApplications,
  '/models/providers': ADMIN_ITEM.providersModels,
  '/security/break-glass': ADMIN_ITEM.breakGlass,
  '/governance': ADMIN_ITEM.llmGovernance,
  '/service-descriptors': ADMIN_ITEM.serviceDescriptors,
};

/**
 * Whether the caller's document opens the page a section moved to. Unknown
 * (still loading, or the document failed) reads as open: the page itself
 * then answers, and a failure never reads as no access.
 */
export function useMovedSectionReach(): (path: MovedPath | undefined) => boolean {
  const identity = useAdminItemAccess(MOVED_ITEMS['/identity-providers']);
  const clients = useAdminItemAccess(MOVED_ITEMS['/client-applications']);
  const providers = useAdminItemAccess(MOVED_ITEMS['/models/providers']);
  const breakGlass = useAdminItemAccess(MOVED_ITEMS['/security/break-glass']);
  const governance = useAdminItemAccess(MOVED_ITEMS['/governance']);
  const descriptors = useAdminItemAccess(MOVED_ITEMS['/service-descriptors']);
  return (path) => {
    if (path === '/security/break-glass') return breakGlass !== 'none';
    if (path === '/governance') return governance !== 'none';
    if (path === '/service-descriptors') return descriptors !== 'none';
    if (path === '/identity-providers') return identity !== 'none';
    if (path === '/models/providers') return providers !== 'none';
    return clients !== 'none';
  };
}

function pageName(path: MovedPath): string {
  if (path === '/identity-providers') return t('pages.admin.nav.identityProviders', 'Identity providers');
  if (path === '/models/providers') return t('pages.admin.console.item.providers-models', 'Providers and models');
  if (path === '/security/break-glass') return t('pages.admin.console.item.break-glass', 'Break-glass');
  if (path === '/governance') return t('pages.admin.nav.governance', 'LLM Governance');
  if (path === '/service-descriptors') return t('pages.admin.nav.serviceDescriptors', 'Service Descriptors');
  return t('pages.admin.nav.clientApplications', 'Client applications');
}

/** The card a moved section shows in place of its editor. */
export function ConfigurationMovedSection({ path }: { readonly path: MovedPath }) {
  const page = pageName(path);
  const reaches = useMovedSectionReach();
  return (
    <Box
      data-testid="admin-configuration-moved"
      sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem', maxWidth: '36rem' }}
    >
      <Typography variant="bodyMedium" color="text.secondary">
        {t('pages.admin.configuration.moved.body', 'These settings have a page of their own: {{page}}.', { page })}
      </Typography>
      {reaches(path) ? null : (
        <Typography variant="bodySmall" color="text.secondary" data-testid="admin-configuration-moved-closed">
          {t('pages.admin.configuration.moved.closed', 'Your roles do not open {{page}}.', { page })}
        </Typography>
      )}
      <Box hidden={!reaches(path)}>
        <Button
          component={Link}
          to={path}
          size="small"
          variant="elitea"
          color="primary"
          data-testid="admin-configuration-moved-link"
        >
          {t('pages.admin.configuration.moved.open', 'Open {{page}}', { page })}
        </Button>
      </Box>
    </Box>
  );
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
