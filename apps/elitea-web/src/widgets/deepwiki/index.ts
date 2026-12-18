// The workspace composes the reader, chat, settings, generation and delete
// (issue 3984); the page renders only it.
export { WikiWorkspace } from './ui/WikiWorkspace';
export type { WikiLinkChange } from './model/useWikiWorkspace';
export { createWikiVersionStorage } from './lib/wikiVersionStorage';
// The chat at full height, on its own route (issue 3990), and what the page
// composes into the docked chat.
export { WikiChatPage } from './ui/WikiChatPage';
export type { WikiChatSlots } from './ui/WikiWorkspaceParts';
// Issue 3994 L8: the settings form's chat-model picker, composed by the page.
export type { SettingsModelPicker } from './ui/WikiSettingsForm';
