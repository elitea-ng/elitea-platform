/**
 * The old Configuration anchors of the LLM gateway editor (ADR-0059 R3.5a,
 * issue 2535). A bookmark of `/configuration#llm_proxy`, or of one tab of it
 * (`#llm_proxy/usage`), opens the page that tab became; `./AdminConsoleOutlet`
 * redirects. The tab keys are the ones the removed editor's tabs used.
 */
import { placeOf, sectionLocation } from './configurationPlacement';

const GATEWAY_TAB_ROUTES: Readonly<Record<string, string>> = {
  status: '/models/status',
  providers: '/models/providers',
  models: '/models/pricing',
  tools: '/models/tool-prices',
  usage: '/models/usage',
  logs: '/models/logs',
  alerts: '/budgets/alerts',
};

/** The section id of the gateway editor (`config_schemas.go`, `llmProxySection`). */
const LLM_PROXY_SECTION = 'llm_proxy';

/** Where an old address of a setting opens now (issue 4788). */
export interface MovedAnchor {
  readonly to: string;
  readonly search?: Record<string, string>;
  readonly hash?: string;
}

/**
 * The new place of `/configuration#<section>` and `/configuration?section=<section>`.
 * A section that stays on Configuration, and an anchor that names no section, open where they are.
 */
export function movedAnchor(hash: string, searchStr: string): MovedAnchor | undefined {
  const gateway = gatewayAnchorRoute(hash);
  if (gateway !== undefined) return { to: gateway };
  const anchor = hash.startsWith('#') ? hash.slice(1) : hash;
  const id = anchor === '' ? (new URLSearchParams(searchStr).get('section') ?? '') : anchor;
  const place = id === '' ? undefined : placeOf({ id });
  if (place === undefined || place === 'configuration') return undefined;
  const location = sectionLocation({ id });
  return {
    to: location.to,
    ...(location.search === undefined ? {} : { search: location.search }),
    ...(location.hash === undefined ? {} : { hash: location.hash }),
  };
}

/** The page an LLM Proxy anchor now opens; `undefined` for any other anchor. */
export function gatewayAnchorRoute(hash: string): string | undefined {
  const anchor = hash.startsWith('#') ? hash.slice(1) : hash;
  const [section, tab] = anchor.split(/[/:.]/, 2);
  if (section !== LLM_PROXY_SECTION) return undefined;
  if (tab === undefined || tab === '') return GATEWAY_TAB_ROUTES['providers'];
  return GATEWAY_TAB_ROUTES[tab] ?? GATEWAY_TAB_ROUTES['providers'];
}
