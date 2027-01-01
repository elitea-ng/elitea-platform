/**
 * Where each Configuration section is shown (issue 4788): on the page of its
 * subject. One table, keyed by the section id the server publishes.
 *
 * A section keeps its id, its keys, its storage and its permission pair. This
 * table only says which page draws it. What a person may see is still the
 * server's answer: the schema list holds the sections the caller may read, and
 * each carries its own `level`. The console item of a page that is closed to a
 * caller opens "with the part they may see" through the `home:<id>` levels
 * below (`standsFor` / `tabItems` in `adminConsoleAreas.ts`), never by widening
 * a permission.
 *
 * `services/elitea-main/internal/api/v2/admin/config_sections_placement_test.go`
 * holds this table to the sections the server publishes: no section is
 * without a place, and no place names a section the server does not have.
 */
import { ADMIN_CONFIG_PAGE_AGENT_POLICIES, type AdminConfigSection } from './api/adminConfigurationApi';

/** Every home that has a page of its own besides Configuration, and Configuration. */
export const ALL_HOMES: readonly SectionHome[] = [
  'configuration',
  'agent-rules',
  'toolkits',
  'providers-web',
  'access',
  'security-signals',
  'client-applications',
  'secrets',
];

/**
 * The console items whose holders can hold a setting (the item that carries each section's permission
 * pair). A caller who opens none of them is never asked for the section list.
 */
export const SETTING_CONSOLE_ITEMS: readonly string[] = [
  'configuration',
  'agent-policies',
  'toolkits',
  'access',
  'identity-providers',
  'providers-models',
  'llm-governance',
  'client-applications',
  'secrets',
];

/** A place that draws sections on a page of its own. */
export type SectionHome =
  | 'configuration'
  | 'agent-rules'
  | 'toolkits'
  | 'providers-web'
  | 'access'
  | 'security-signals'
  | 'client-applications'
  | 'secrets';

/** A section whose editor is a page of its own: no row, no form, here. */
export interface OwnPage {
  readonly page: string;
}

type Place = SectionHome | OwnPage;

const OWN = (page: string): OwnPage => ({ page });

/** Every section the server publishes, and where it is drawn. */
const PLACES: Readonly<Record<string, Place>> = {
  // Agent rules: the sections the server tags `agent_policies`, and the three that left Configuration.
  run_caps: 'agent-rules',
  agent_monitoring: 'agent-rules',
  delegation: 'agent-rules',
  agents: 'agent-rules',
  proactivity: 'agent-rules',
  approvals: 'agent-rules',
  approval_policy: 'agent-rules',
  notifications: 'agent-rules',
  ai_disclosure: 'agent-rules',
  platform_preamble: 'agent-rules',
  agent_lifecycle: 'agent-rules',
  credential_review: 'agent-rules',
  code_packages: 'agent-rules',
  browser: 'agent-rules',
  remote_agents: 'agent-rules',
  catalogue: 'agent-rules',
  worker_egress: 'agent-rules',
  guardrails: 'agent-rules',
  agent_publishing: 'agent-rules',
  skill_publishing: 'agent-rules',
  // Toolkits, tab Settings.
  mcp_configuration: 'toolkits',
  mcp_servers: 'toolkits',
  // Providers and models. The circuit breaker stops agents, so it is an agent rule.
  web_search: 'providers-web',
  circuit_breaker: 'agent-rules',
  // What a chat with no agent may find and start by itself is a rule about agents.
  chat_discovery: 'agent-rules',
  // Access, tab Settings.
  session_policy: 'access',
  entitlement_export: 'access',
  // What a backup file may hold is a rule about data leaving the platform, like the entitlement export.
  project_backups: 'access',
  // Security signals.
  security_signals: 'security-signals',
  // The subject's own page.
  cloud_executor: 'client-applications',
  native_client_policy: 'client-applications',
  client_telemetry: 'client-applications',
  default_secrets: 'secrets',
  // Pages that are the editor.
  auth: OWN('/identity-providers'),
  native_clients: OWN('/client-applications'),
  microsoft_apps: OWN('/client-applications'),
  llm_proxy: OWN('/models/providers'),
  governance: OWN('/governance'),
  service_descriptors: OWN('/service-descriptors'),
  email: OWN('/email'),
  branding: OWN('/branding'),
  break_glass: OWN('/security/break-glass'),
  // What stays: the settings of the platform that have no other subject.
  resources: 'configuration',
  dedicated_banner: 'configuration',
  maintenance: 'configuration',
  support_assistant: 'configuration',
  voice_features: 'configuration',
  analytics: 'configuration',
  share_links: 'configuration',
  markdown_images: 'configuration',
  agentic_administration: 'configuration',
  coding_clients: 'configuration',
};

/** The sections the server tags for the Agent rules page keep that tag. */
export function placeOf(section: Pick<AdminConfigSection, 'id' | 'page'>): Place | undefined {
  if (section.page === ADMIN_CONFIG_PAGE_AGENT_POLICIES) return 'agent-rules';
  return PLACES[section.id];
}

/** The home of a section; a section this build has no place for stays on Configuration, never dropped. */
export function homeOf(section: Pick<AdminConfigSection, 'id' | 'page'>): SectionHome | OwnPage {
  return placeOf(section) ?? 'configuration';
}

export function isOwnPage(place: SectionHome | OwnPage): place is OwnPage {
  return typeof place !== 'string';
}

/**
 * Fields of a placed section that the page already owns as a control of its
 * own: the form leaves them out, and a save never sends them, so what the
 * page's control stored stays as it is. The Search and web providers table
 * holds the switches and the default provider (`useWebSearchPolicy`).
 */
const OWNED_BY_THE_PAGE: Readonly<Record<string, readonly string[]>> = {
  web_search: ['enabled_providers', 'default_search_provider'],
};

/** The section as its page's form shows it: without the fields the page owns. */
export function formOfSection(section: AdminConfigSection): AdminConfigSection {
  const owned = OWNED_BY_THE_PAGE[section.id];
  if (owned === undefined || section.fields === undefined) return section;
  return { ...section, fields: section.fields.filter((field) => !owned.includes(field.key)) };
}

/** The sections drawn at a home, in schema order. */
export function sectionsAt(sections: readonly AdminConfigSection[], home: SectionHome): readonly AdminConfigSection[] {
  return sections.filter((section) => homeOf(section) === home);
}

/** The best level the caller has on the sections placed at a home: `null` when none is listed. */
export function bestHomeLevel(
  sections: readonly Pick<AdminConfigSection, 'id' | 'page' | 'level'>[],
  home: string,
): 'read' | 'write' | null {
  const levels = sections.flatMap((section) => {
    const place = homeOf(section);
    return !isOwnPage(place) && place === home
      ? [section.level === 'write' ? ('write' as const) : ('read' as const)]
      : [];
  });
  if (levels.includes('write')) return 'write';
  return levels.length > 0 ? 'read' : null;
}

/** The ids the table places: for the test against the server's list. */
export function placedSectionIds(): readonly string[] {
  return Object.keys(PLACES);
}

/** The path and hash that open a section: the new place of an old `/configuration#id` address. */
export function sectionLocation(section: Pick<AdminConfigSection, 'id' | 'page'>): {
  readonly to: string;
  readonly search?: Record<string, string>;
  readonly hash?: string;
} {
  const place = homeOf(section);
  if (isOwnPage(place)) return { to: place.page };
  switch (place) {
    case 'agent-rules':
      return { to: '/agent-policies', hash: section.id };
    case 'toolkits':
      return { to: '/toolkits/settings', hash: section.id };
    case 'providers-web':
      return { to: '/models/web-providers', hash: section.id };
    case 'access':
      return { to: '/access', search: { tab: 'settings' }, hash: section.id };
    case 'security-signals':
      return { to: '/security/signals/settings', hash: section.id };
    case 'client-applications':
      return { to: '/client-applications', hash: section.id };
    case 'secrets':
      return { to: '/secrets', hash: section.id };
    case 'configuration':
      return { to: '/configuration', hash: section.id };
  }
}
