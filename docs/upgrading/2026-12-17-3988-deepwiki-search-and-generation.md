# DeepWiki search and generation (issues 3988, 3989)

**Who is affected:** users of the web app's `/deepwiki` page, and the desktop app, which wraps the web build. The mobile app has no DeepWiki screen. There is no API, contract, configuration or database change; nothing to do on upgrade.

## What changes for users

- **Desktop ⌘K.** On a DeepWiki page, `⌘K` / `Ctrl+K` (the key, or the menu bar's command) opens the wiki search instead of the command palette; everywhere else it opens the palette as before. The sidebar's palette button is unchanged.

- **Search.** `⌘K` / `Ctrl+K`, or **Search** in the wiki header, opens a search over the open wiki version: page titles, and the content of every page. A content result opens its page at the heading it sits under, highlighted. A query the wiki does not answer is handed to the wiki chat (**Ask**) with the question already typed.
- **Generate.** The **Generate** toggle and the generation panel are gone. The header has one split button: **Regenerate** (confirmed first), or **Stop generation** while a run is in progress; **▾** holds the planner, **Skip tests**, and the free generation slots as a sentence ("2 of 5 generation slots free"). The bare `N/M` slots chip is gone: it was read as page progress.
- **Progress.** A running generation shows at the foot of the page tree: the step and the elapsed time, then, as the generator reports pages, how many are written ("12 of 24 pages", with failed pages counted) and which. The full step log is behind **Show steps**.
- **States.** With no wiki, the page shows one **Generate wiki** button and the repository and branch (or folder) it will read. A first generation shows its progress there instead of an empty page. A wiki generated from a source the user cannot read says so and shows nothing of the wiki.

## Notes for operators

- The search runs in the browser, in a Web Worker: a same-origin module file the build emits, which the web CSP's `worker-src 'self'` and the desktop CSP's `script-src 'self'` already allow, as for the PDF viewer's worker. Where no worker can start, the search runs on the page instead. The first search of a wiki version reads that version's pages through the existing artifact read route, six at a time, and keeps them in the page cache the reader uses. Nothing is indexed on the server.
- The page counts in the progress card come from the generator's page-progress events (issue 3985). A generator that sends none (the e2e fixture runner) shows the step and the elapsed time only. The search reads each version's own page keys and skips the pages the manifest marks as failed.

## Tests

- Unit: `features/wiki-search` (index, snippets, sections, worker protocol, client, rows, shortcut, palette) and `widgets/deepwiki` (split button, progress card, hero and restricted states, heading flash, term highlight, workspace search and Ask hand-off).
- E2E: DWIKI-024 (`⌘K` search, jump to a heading, Ask hand-off) and DWIKI-025 (a regenerate with progress at the foot of the tree, then stop). DWIKI-005, 005b, 006 and 014 now use the hero and the progress card.
