// The workspace composes the reader, chat, settings, generation and delete
// (issue 3984); the page renders only it.
export { WikiWorkspace } from './ui/WikiWorkspace';
export type { WikiLinkChange } from './model/useWikiWorkspace';
export { createWikiVersionStorage } from './lib/wikiVersionStorage';
