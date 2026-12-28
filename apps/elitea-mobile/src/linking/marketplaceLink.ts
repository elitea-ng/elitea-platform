import { isObjectId } from '@/api/ids';
import { splitAppLink } from '@/linking/appLinkPath';

/**
 * Marketplace links (ADR-0051: the web's Catalog / Agent HUB is the Marketplace).
 *
 * The web app's addresses, as a person shares or bookmarks them, open the
 * matching screen of the app:
 *
 *   marketplace                       -> /discover        (the Marketplace tab)
 *   marketplace/agents/<id>           -> /discover/<id>   (an agent's sheet)
 *   elitea-catalog, agents-hub        -> the same two, by `?agentId=` (the old shared link)
 *
 * `marketplace/skills/...` and `?kind=skills` open the tab: skills are not on
 * the phone. The link may carry the app's scheme (`elitea://marketplace`) or be
 * the bare path expo-router hands over. A link a person made up (an id that is
 * not a GUID, an old number included) opens the tab, never a route that does not exist. The route
 * keeps the name `discover`; only what a person reads says Marketplace.
 */

const TAB = '/discover';

/** The screen a Marketplace link names, or null when the link is something else. */
export function routeForMarketplaceLink(raw: string): string | null {
  const link = splitAppLink(raw);
  if (link === null) return null;
  const { namespace, segments } = link;
  if (namespace !== 'marketplace' && namespace !== 'elitea-catalog' && namespace !== 'agents-hub') return null;
  // A dot segment or an encoded slash opens the tab, never a route built from the segments.
  if (link.unsafe) return TAB;
  if (namespace === 'marketplace') {
    const id = segments[1]?.toLowerCase() === 'agents' ? segments[2] : undefined;
    return id !== undefined && isObjectId(id) ? `${TAB}/${id.toLowerCase()}` : TAB;
  }
  const id = new URLSearchParams(link.query).get('agentId');
  return id !== null && isObjectId(id) ? `${TAB}/${id.toLowerCase()}` : TAB;
}
