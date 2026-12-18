/**
 * DWIKI-001 `/deepwiki` — the native wiki browser.
 *
 * THIN BY DESIGN (issue 3984): the page decides whether the feature is on and
 * hands the toolkit to the workspace (`widgets/deepwiki` `WikiWorkspace`),
 * which composes the header, the page tree, the reader, generation, settings,
 * delete and the chat. It does not fetch: that is the features' models, per
 * spec §3 (a page that fetches is a page that cannot be reused).
 *
 * BEHIND `BackendCapability.deepwiki`, WHICH IS ON. It was off while the
 * PROVIDER wrote wiki content through a path family elitea-main serves no
 * route in — the browser would have listed nothing, on a screen with no way
 * to tell that from "you have not generated a wiki yet". #665 fixed the
 * provider's client to write where this reads, so the flag flipped with it.
 *
 * WHAT THE FLAG DOES NOT BUY. Generating and chatting need the provider
 * SERVICE to be reachable through the facade; a deployment without one lists
 * and reads wikis and refuses to generate. That is a deployment fact, not a
 * capability this flag gates, and the generation panel reports it rather
 * than this page hiding.
 */
import type { RepositoryIdentity, ToolkitSettings } from '@/entities/wiki';
import type { WikiLink } from '@/features/wiki-browser';
import { WikiWorkspace, type SettingsModelPicker, type WikiChatSlots, type WikiLinkChange } from '@/widgets/deepwiki';
import { hasBackendCapability } from '@/shared/config/backendCapabilities';

export interface DeepWikiProps {
  readonly projectId: string;
  readonly identity: RepositoryIdentity | null;
  readonly toolkitId?: string;
  readonly settings?: ToolkitSettings;
  /** The toolkit row as last read; the settings panel PUTs the whole of it back. */
  readonly toolkit?: Record<string, unknown>;
  /** The URL's `?page=…#slug` and how to change it; absent, the page and heading are local state. */
  readonly link?: WikiLink;
  readonly onLinkChange?: WikiLinkChange;
  /** The chat's model picker and full-height hand-off (issue 3990). */
  readonly chat?: WikiChatSlots;
  /** The settings form's chat-model picker (issue 3994 L8). */
  readonly settingsModelPicker?: SettingsModelPicker;
}

export function DeepWiki(props: DeepWikiProps): React.JSX.Element | null {
  if (!hasBackendCapability('deepwiki')) return null;
  return <WikiWorkspace {...props} />;
}
