# Elitea AI: target screens

Layouts for each main screen. The tokens are in `design-tokens.json` and the components in
`design-system.md` (section numbers such as §4.5 refer to that file). The wireframes are
schematic, at a 390×844 pt phone. `G` marks the gradient ground and `[glass]` a glass
surface.

**Light and dark.** Every screen uses the same layout in both schemes. Only tokens change:

| | Light | Dark |
|---|---|---|
| Ground | flat Paper `#FFFFFF` (brand v3: no gradients) | flat Ink `#0B0B18` |
| Glass | white α .72 | `#1A2036` α .72 |
| Accent (signal: links, focus, active) | indigo `#4A4DE8` (or the corrected workspace accent) | cyan `#00BFE6` with Ink `accentOn` |
| Primary (filled buttons, send) | indigo `#4A4DE8`, white label | indigo `#4A4DE8`, white label |
| Status bar | `dark-content` | `light-content` |

- The status bar is set from the scheme via `expo-status-bar` `style="auto"`.
- Android is edge-to-edge in both schemes, with a transparent system navigation bar. The
  content pads by the inset.

## Route map (target)

```
/connect                 stack root when no workspace (existing route)
/connect/confirm         ConnectConfirm (existing component, own screen)
/sign-in                 (existing)
/(tabs)/(home)           Home, the `/` route and the first tab (shipped)
/(tabs)/chats            the conversation list, `/chats` (shipped)
/(tabs)/discover         the Marketplace tab, the workspace's published agents (shipped)
/my-agent/[id]           one of my agents: start a chat, change its text (§6)
/(tabs)/search           the Search tab: ONE search over chats and Marketplace agents (§3a)
/settings                Settings: pushed above the tabs from the avatar, with a Back button (§8)
/c/[id]                  chat thread: stack above the tabs, tab bar hidden
/voice                   full-screen modal
/new                     agent picker: sheet
/notifications           pushed from the bell
/projects, /workspaces   project and workspace switchers: sheets with detents (shipped)
/wikis                   Settings › Wikis: the project's DeepWikis, read only (§8a, shipped)
/wiki/[toolkitId]        one wiki: version chips and the page tree (§8a, shipped)
/wiki/[toolkitId]/page   one page: ?page=<tree id>&version=<id>&slug=<heading> (§8a, shipped)
```

The lock gate (`LockGate`) and the privacy cover sit above everything, unchanged in
behaviour and restyled (§9).

---

## 1. Connect, confirm, sign-in

### 1a. Connect (welcome)

```
G ───────────────────────────────
           (status bar)

        [ Elitea mark, 160 ]          decorative
           on mint pedestal

        Meet Elitea AI              title1, centred
   Your workspace's AI agents,        callout, textSecondary
       in your pocket.

  ┌──────────────────────────────┐
  │ ⌖  Scan workspace QR code    │    filled pill (accent), 50/48
  └──────────────────────────────┘
  ┌──────────────────────────────┐
  │    Enter server address      │    tonal pill (accentSoft)
  └──────────────────────────────┘
     Privacy · Help                   caption, text buttons
──────────────────────────────────
```

- When "Enter server address" is chosen, the buttons are replaced in place by a text
  field labelled "Server address", placeholder `acme.example.com`.
  - `keyboardType="url"`, `autoCapitalize="none"`, `autoCorrect={false}`,
    `textContentType="URL"`.
  - The field has an inline "Continue" button.
  - Errors from `parseConnectLink` show under the field in `danger`, with an icon.
- **MDM pre-set:** the screen skips straight to Confirm.
- **Accessibility type sizes:** the Elitea mark shrinks to 96 and the content
  scrolls.
- The palette is always the product's here, because no brand is applied before confirmation.

### 1b. Confirm workspace (existing `ConnectConfirm`)

```
G ───────────────────────────────
 ‹ Back
          ┌──────────┐
          │  LOGO 56 │          workspace logo mark (after pack load), else
          └──────────┘          monogram tile on surface
        Acme Corp AI            title2: product.name from the pack
     acme.example.com           headline, SYSTEM FONT, textPrimary (never truncated;
                                wraps; selectable)
 ┌────────────────────────────┐
 │ 🔒 Secure connection (TLS) │  surface card, footnote rows
 │ ✓ Supports Elitea AI     │  (capabilities from discovery)
 └────────────────────────────┘
  Only connect to workspaces you trust.   footnote, textSecondary
 ┌────────────────────────────┐
 │        Connect             │  filled pill
 └────────────────────────────┘
          Cancel                text button
```

- **No Elitea mark on this screen.** The workspace identity must dominate it (design-system
  §3.5 and §5).
- The pack's accent is **not** applied yet. Buttons are the product indigo, so the workspace
  cannot style the trust decision.

### 1c. Sign-in

```
G ───────────────────────────────
  ┌──────┐   ┌──────┐
  │ mark │   │ LOGO │      two separate 64 pt tiles, 16 pt apart
  └──────┘   └──────┘
   Sign in to Acme Corp AI          title2
   acme.example.com                 footnote, system font
 ┌────────────────────────────┐
 │  Continue with SSO         │     filled pill (brand accent now applies)
 └────────────────────────────┘
   You'll sign in on acme.example.com footnote
   in a secure browser window.
         Use a different workspace    text button (wipe-confirm flow)
```

- iOS shows its own sheet: '"Elitea AI" Wants to Use "acme.example.com" to Sign In'.
  Android opens a Custom Tab.
- **Progress:** the button shows a spinner and the label "Signing in…". Cancelling
  returns here silently.

---

## 2. Home (tab 1) and the tab bar

```
G ───────────────────────────────
 (●)   ( LOGO20 Acme Corp AI ▾ )   [glass ◯ 🔔³]   avatar 36 (opens Settings), workspace pill, bell 40 with badge
 Hello, Alex                    display; "Alex" in accent
 What can I help with?          display, textPrimary

 Recent chats                     See all
 ┌──────────────────────────────────┐
 │ [av] Make my website after…   (↗)│   history rows (§4.4), max 5
 │      Research · 2h               │
 ├──────────────────────────────────┤
 │ [av] Start local film club…   (↗)│
 └──────────────────────────────────┘
 ┌──────────────────────────────────┐
 │ (+)  Message…               (🎙) │   the Message bar (§4.12): iOS 26 bottom accessory,
 └──────────────────────────────────┘   a fixed bar above the tab bar elsewhere
[ Home ] [ Chats³ ] [ Marketplace ]  ( 🔍 )   tab bar; Search is its own round button on iOS 26
```

- **Tabs:** Home, Chats (with the unread badge), Marketplace and Search. **Settings is not a
  tab:** the avatar at the top left of every tab opens it (§8) as a pushed screen with a Back
  button. The Message bar is on Home, Chats and Marketplace, not on Search (§3a).
- **The Message bar** replaces the "Message…" box in the middle of Home and the New chat icon
  of Chats. A tap on "Message…" opens New chat with the keyboard up (§2a); "+" opens Photo
  library / Files (New chat opens the picker once, like the old chips); the mic dictates. At
  accessibility text sizes, and in the minimised accessory, only "Message…" is shown (the "+"
  and the mic are one tap further, in New chat's own composer): the accessory cannot grow with
  the text.
- **Minimising is off:** the tab bar stays whole while a list scrolls, so another tab is always
  one tap away (`TAB_BAR_MINIMIZES`, `src/ui/tabs.ts`). Lists end with `BOTTOM_BARS_CLEARANCE` so the last row can
  always scroll clear of the bars.

- **The workspace pill is in the middle of the bar**, between the avatar and the bell, and stays
  there on scroll. At accessibility text sizes it stands above the greeting instead, because the
  bar cannot grow with the text.
- **Project scope:** the workspace pill shows the *workspace*. When there are several
  projects, it reads "Acme Corp AI · Marketing" (the project replaces the old header
  `ProjectChip`).
- **Pull to refresh** reloads recents and notifications.
- **Starting a chat is the Message bar** (above). Home has no box, chips or action cards of its
  own: they repeated each other. There is **no composer on Home**: New chat has it. This keeps
  Home clear of the keyboard.
- **Empty (no chats yet):** "Recent chats" is replaced by the empty state (Elitea mark
  96, "Ask me anything", "Your chats show up here. Start one from the Message bar below.").
  It has **no button of its own**: the Message bar already starts a chat.
- **No active project** (none, or all suspended): the greeting and the workspace pill stay;
  "Recent chats" is replaced by the Elitea mark empty state "No active project". The Message
  bar stays (a host-wide accessory cannot hide per screen); New chat then says "No project selected".
- **Offline:** the `warningSoft` offline strip sits under the workspace pill. Cards still
  work (the outbox), Talk is disabled with the reason "Voice needs a connection", and the
  recent rows come from the encrypted cache.
- **iOS:** on scroll the greeting goes under the bar, which gets the app's own ground. The
  avatar, the workspace pill and the bell stay (at accessibility text sizes: an inline "Home"). **Android:** an M3 medium top app bar, which behaves the same
  way.
- **Dark:** the cards are glass `#1A2036` α .72 with a top hairline. The accent "Alex" is
  cyan `#00BFE6`.

### 2a. New chat (`/new`)

The real thread frame with no conversation behind it: the empty state in the middle, the composer
at the bottom with the keyboard ready, and a chip above the text field that says where the
message goes.

- **Empty state:** a model chat says "Ask anything" with the usual suggestions; an agent shows
  its icon, "Ask {agent} anything", its welcome text and its conversation starters. A suggestion
  goes into the text field and is never sent by itself.
- **Chip** ("To: Default model", or the agent or model name): opens the list that used to be the
  whole screen: search, Suggested, Agents, Chat with a model, and **Create an agent below the
  lists** (client contract 1.28). A pick returns to the composer with the typed text kept
  (it is kept per project as the "new" draft); Cancel returns too. Picking the project default
  model makes the chip read "Default model" again.
- **The conversation is created by the first Send, once.** The text goes to the new thread in an
  in-memory hand-over (`handOffFirstMessage`, set only by this Send), and the thread sends it
  once when it can answer. A double tap or a slow network makes one conversation; a failed
  create keeps the text and shows "Couldn't start the conversation. Try again." (Send again
  tries again). A refusal by the thread puts the text back in its composer with the reason.
  Leaving without sending creates nothing.
- **Files:** the upload needs a conversation, so the paperclip (Photo library, Files) is the one
  action that creates it before Send: it opens the new thread with the picker, and the typed text
  waits in that thread's text field (not sent).
- **No default model in the project** (or the models failed to load): the list opens at once;
  the pick goes to the composer; Cancel leaves. **Loading:** Send says "Still loading the
  default model. Try again in a moment." **Offline:** Send says "You're offline. Connect to
  start your chat." and keeps the text. **No project:** "No project selected".
- **Hand-overs** (Siri, Shortcuts, Home): the agent a Siri hand-over names is preselected only
  while the app is unlocked and the agent is listed in the project; its question goes in the text
  field and is never sent; Home's Dictate starts dictation; Home's photo and file chips make the
  chat and open the picker (see Files). A URL can set none of these.

- **Web search by default.** When the person turned on Web search for new chats in their settings
  (`default_web_search_enabled`), a model chat starts with the web search toolkit of the project
  (`web`, else `tavily`). Without such a toolkit, or when it cannot be read within three seconds,
  the chat starts without search. A chat with an agent keeps the agent's own tools.
- Beside the open keyboard the mark is small (48), so that the suggestions stay in sight.

## 3. Chat list (tab 2, "Chats")

```
 (●)     [Project ▾]       [🔔³]        avatar, the project switcher in the middle, the bell. No
 [Chats | Local work]                   title: the tab bar names the screen. (Large text: the switcher
                                        is the list's first line.) Chats / Local work for a person
                                        who has desktop threads
 PINNED
 ┌──────────────────────────────────┐   inset-grouped list (surface)
 │ [av] Q3 planning            9:41 │
 │      Research: Here's the dr…  • │   unread dot
 ├──────────────────────────────────┤
 TODAY
 │ [av] Film club charter     Yesterday
 │      You: draft the bylaws        │
 └──────────────────────────────────┘
```

- Rows are grouped by Pinned, Today, Yesterday, This week and Older. The group headers
  use the footnote role, uppercase on iOS and sentence case on Android.
- **Activity** (client contract 1.12): a trailing glyph shows a running turn (a spinner), a
  chat that waits for the user (an amber ring with a dot) or a recent unread answer (a filled
  dot; the title is bold); a chat already read has none. A group header with rows
  that wait for the user says "N needs you" in the warning colour; a tap on it opens the one
  such chat, or, with several, shows only them (with a note under the group) until tapped
  again. Opening a chat marks it read.
- **Avatar:** the agent icon if it has one, else the Elitea mark (with the single-use
  rule, design-system §4.6 and §5), else a monogram.
- The pull-to-refresh spinner shows only for a refresh the person pulled (`PullRefresh`), never
  for a list that reads again on its own.
- Swipe actions follow design-system §4.11 (as built: §13), here and on Home's recent chats. Long-press opens Pin, Rename,
  Fork, Archive and Delete. Pin and Rename need client contract 1.4. Fork (client contract
  1.11) copies the whole chat into a new one and opens it; it needs a connection. Archive needs client contract
  1.10 and the permission the web app checks (`models.chat.conversation.edit`); it is queued
  like Pin (offline too), the row leaves at once and comes back if the workspace refuses it.
- **Archived chats** (`/archived`, client contract 1.10): a row at the end of the list opens the
  project's archived chats (`archived=only`, as the web app's page: the archive is the
  project's, like the pin), each with who archived it, and Unarchive (same permission as
  Archive). Online only. From 1.10 the sync asks the delta with `archived=include`: a chat
  archived elsewhere stays on the device with its transcript (out of the list, Pinned and
  search) and comes back with it on unarchive.
- Fork shows the row as busy ("Forking…", spinner) until the new chat opens; a fork that
  lands after a workspace or project switch does not open it.
- **There is no search field here any more:** Search is the fourth tab (§3a). The Archived
  chats row (end of the list), the Chats / Local work switch and the project switcher stay on
  this screen. The New chat icon is gone: the Message bar above the tabs is New chat.
- **Empty:** the Elitea mark with [New chat].
- **iPad (regular width, ≥ 700 pt: full screen, 2/3 Split View, a wide Stage Manager window):**
  two panes, this list on the left (about a third, 320–400 pt) and the selected chat on the
  right, with its own bar (title and actions); the navigation bar is the list's, with an inline
  title. A tap selects (highlighted, read as selected, no chevron); nothing selected shows "No
  chat selected" with New chat. Below 700 pt (1/3 and most 1/2 splits) it is the phone stack.
  The selection survives a change of width: collapsing pushes the open chat, and a chat opened
  on its own screen is the one selected when the two panes come back. It is per workspace and
  project and wiped with the session.

## 3a. Search (tab 4, `/search`)

```
 (●) Search                    [🔔]     large title; avatar leading
 Chats are searched on this device     footnote: only chats this device has saved
 only: their titles and the messages…
 CHATS
 ┌──────────────────────────────────┐   the Chats list's rows: swipe, long press, a11y actions
 │ Lisbon trip planning        1d  ›│
 │ …the lisbon airport transfer…    │   matched passage
 └──────────────────────────────────┘
 MARKETPLACE
 ┌──────────────────────────────────┐   the Marketplace's agents; a row opens the agent sheet
 │ [icon] Northwind Travel Planner ›│
 └──────────────────────────────────┘
[ Home ] [ Chats ] [ Marketplace ]  ( 🔍 )   no Message bar here
 ( 🔍 Search chats and agents        )   iOS 26: the field, at the bottom, above the keyboard
```

- **One search, two labelled groups.** The chat group is the on-device full-text search over
  titles and messages (`src/db/search.ts`; Local work threads join it where the workspace has
  them); the Marketplace group is the server's search of the public agents (name and
  description, 300 ms after typing pauses). The Chats group reuses the Chats list's rows and
  actions; the agent rows open `/discover/[id]`.
- **Honest about the limit.** The workspace offers no conversation search (the generated
  client's `listConversations` has no search parameter), so the screen says, above the results
  and in the empty states, that chats are searched on this device only. When the Marketplace is
  not offered (below client contract 1.3) its group is left out; when it fails, the group says so
  with Try again.
- **Where the field is.** iOS 26: the Search tab has `role="search"`, so the system draws it as its
  own round button at the right of the tab bar; selecting it opens the field at the bottom,
  above the keyboard, and the Message bar is hidden (`bottomAccessoryHidden`) while the tab is
  selected. Before iOS 26 and on Android it is a normal tab with the system search field in the
  navigation bar (Android opens it at once).
- **Before typing:** "Search chats and agents" and what is searched. **Nothing found:** the mark
  and "Nothing found for '…'".
- **What moved here.** The search fields at the top of Chats and Marketplace are gone. Filters
  (the Chats / Local work switch, category chips, grid/list), Archived chats and the
  Marketplace's categories stay on their own screens.

## 4. Chat thread (`/c/[id]`)

```
 ‹  [av] Research ▾        [⋯]        nav bar: agent avatar + name (tap → participants
    Acme Corp AI                       sheet); subtitle footnote = workspace/project
 ─────────────────────────────────    flat `background` (no gradient behind text)
                    ┌───────────────┐
                    │ Hey, can you  │  user bubble (accent fill, white text)
                    │ summarise…    │
                    └───────────────┘
 [av] Research · 9:41
 ┌───────────────────────────────┐
 │ Absolutely. Here's the …      │    agent bubble (surface + hairline)
 │ ▸ Used 2 tools ✓              │    tool steps, collapsed
 └───────────────────────────────┘
  ⧉ 👍 👎 🔊 ↻ ⋯                      action row (latest answer only; ↻ when it can regenerate)

 ┌ Approval needed ───────────────┐   approval card (§4.7), warning edge
 │ Research wants to run          │
 │ send_email on acme.example.com │
 │ [Approve] [Reject] [Details]   │
 └────────────────────────────────┘
 ┌──────────────────────────────────┐
 │ (+)  Message Research…   (🎙)    │   floating glass composer (§4.5)
 └──────────────────────────────────┘
```

- **Scrolling:** the list is inverted and anchored at the bottom. A "Jump to latest"
  glass circle (↓) appears when scrolled up and a new token arrives, with an
  accessibility announcement.
- **Header "⋯" menu:** Participants, Rename, Share transcript (copy), Delete.
- **Fork from here** (client contract 1.11): in a settled message's actions sheet (a question
  or an answer; not while its answer streams or waits for the user). It opens the new chat at
  once. A fork needs a connection: offline, or when the fork point is not settled yet (409
  `fork_point_unsettled`), the thread says so above the composer. A fork shows "Forked from
  <name>" above its transcript, which opens the source while the reader can still see it.
- **Mentions:** `@` opens the mention picker above the composer, and `/` opens the slash
  picker (existing `SuggestionStrip`).
- **Drafts:** text typed and not sent stays in that chat's composer when you leave it (another
  chat, another project, the background); an accepted send clears it. It survives a relaunch
  only where the workspace policy allows offline storage (`composerDrafts.ts`).
- **States:** the thinking indicator (Elitea mark and dots), streaming (words fade in), error
  (inline `dangerSoft` row "Couldn't get a reply · Retry"), offline outbox messages
  (clock glyph and "Waiting to send"), and paused tool calls (approval card).
- **Android:** predictive back is on (`predictiveBackGestureEnabled: true`, app shell
  redesign): Android 16 shows the system back preview. The system back closes sheets first,
  then pops. The composer rides the IME insets under edge-to-edge
  (`react-native-keyboard-controller`).
- **Dark:** user bubbles are `#5B2541` with white text, and agent bubbles `#221F28` with
  no border.
- **Under a finished answer** (#4044, #4016): "Some tools were not available in this reply"
  (a glass card, the toolkit, its type and the reason, as on web; a single left-out tool only
  when the reply called it), then a **Sources** row: a chip per `<wiki_page>`,
  `<code_source>` and `<document_source>` marker and per Inventory entity an
  `inventory_search` call cited. A wiki chip opens `/wiki/[toolkitId]/page` when the answer
  queried one wiki; an entity chip opens the web app's Inventory, Entities tab searched for it; anything
  else is a label. The participants sheet adds a toolkit of the project ("Add toolkit", next to
  "Add agent"; agents and models both get its tools) and removes one. It shows, under a toolkit's row, why it cannot run
  (#4010): the newest answer's reason, or "Credential … is not found.".
- **As built** (`feat/redesign-chat`, design-system.md §10): the approval card closes the
  transcript inline; the header keeps Export and Participants as bar buttons (the "⋯" menu and
  the avatar title are not built); dictation's listening state is the voice-orb card above the
  composer rather than the full-screen `/voice` modal, which stays unbuilt.

## 5. Voice (`/voice`, full-screen modal)

```
G ───────────────────────────────
 (✕)      ( ● Listening )      (⋯)     close · status pill · menu
           Listening…                  title1
   "Summarise yesterday's meeting      transcript (body, textSecondary,
    and draft a follow-up"              live, ≤4 lines)

              ◯◯◯◯◯
            ◯  ORB  ◯                  220 pt orb, decorative
              ◯◯◯◯◯

 ┌──────────────┐ ┌──────────────┐     suggestion cards: shown only before speech
 │ (≋)      (↗) │ │ (✦)      (↗) │
 │ Read last    │ │ Continue in  │
 │ answer aloud │ │ text         │
 └──────────────┘ └──────────────┘
    (⌨)        ( 🎙 72 )        (✕)    keyboard · mic (accent when recording) · cancel
```

- **States:** idle ("Tap to talk"), listening (red dot + "Listening"), paused
  ("Paused"), processing ("Getting that ready…"), and error ("Didn't catch that · Try
  again").
- **Before first use:** a permission primer appears *before* the OS prompt, as a sheet
  with the Elitea mark, one line explaining why, and [Allow microphone]. If permission
  was denied, the sheet shows a deep link to Settings.
  - This is blocked today: `app.config.ts` sets `microphonePermission: false`.
- The orb tint follows the corrected brand accent hue at stop 0 (decorative).
- **Dark:** the orb stops are `#C2477E`, `#6F5BB8` and `#2F8C7E` with a dimmer highlight.

## 6. Marketplace (tab 3)

```
 (●)                        [▦]        avatar leading, the grid/list button; no title
 [ Marketplace | My agents ]           which agents are shown
 [All] [Recent] [Favourites]           category chips (when there are two or more)
 ┌──────────────┐ ┌──────────────┐
 │ [icon 48]    │ │ [mark 48]    │     agent cards (glass, r22)
 │ Research     │ │ HR helper    │     headline
 │ Finds and …  │ │ Answers pol… │     footnote, 2 lines
 │ [ Chat ]     │ │ [ Chat ]     │     tonal pill
 └──────────────┘ └──────────────┘
```

- **Shipped (client contract 1.3) as a tab**: the native tab bar (`(app)/(tabs)`) has
  Home, Chats, Marketplace and Search. There is no search field on this screen: Search is the
  fourth tab (§3a). `/discover` is the tab's
  root; `/discover/[id]` is pushed above the tabs, like a thread. The tab is there on every
  workspace (a changing tab set would remount the bar and every tab's content); below 1.3
  its screen says "Marketplace isn't available", and it waits while the workspace is not yet known. It lists the workspace's PUBLIC agents (`listPublicApplications`, 20 per page),
  and, under **My agents**, the ones the person wrote in the active project; see `docs/design.md` "Discover".
- Target: data from `fetchAgents(projectId, search)`, 50 per page, loaded as you scroll.
- Tapping a card opens an agent detail sheet: icon (48), name, description, [Start chat],
  [Talk].
- **My agents:** the active project's agents that name the person as an author, the last changed
  first, without pipelines and without agents installed from the Marketplace. The bar has **+**
  (New agent, the builder) in place of the grid/list button. A row opens `/my-agent/[id]`: Start
  chat, then the name, the description and the instructions as fields with **Save** in the bar.
  Leaving with unsaved text asks first. A published version, or a person without the right to
  edit, gets the same screen read-only with the reason. Before a save the agent is read again: if
  somebody changed it meanwhile, nothing is saved and the screen says so. The model, tools and
  starters are edited on the web.
- At accessibility sizes the grid becomes a 1-column list.

## 7. Notifications (`/notifications`, pushed from the bell)

```
 ‹  Notifications            Mark all read
 TODAY
 ┌──────────────────────────────────┐
 │ (●) [icon] Research finished     │  unread dot + bold title
 │      "Q3 planning" · 5 min       │
 ├──────────────────────────────────┤
 │     [icon] Approval needed       │  warning icon; tap → thread at the card
 │      send_email · 1h             │
 └──────────────────────────────────┘
```

- In-app only (push is out of the MVP). The list is fed by the existing
  `notificationStream`.
- Each row's label is "{title}, {detail}, {time}, unread".
- A tap marks the row as read and opens what it names: the conversation of a mention, a finished
  run, an agent's note or an approval, or the security signal. A row that names nothing is only
  marked as read; once read it has no press state.
- **Empty:** Elitea mark (96), "You're all caught up".
- New items show a glass toast on any screen ("Research finished · View"). It is not
  shown while VoiceOver is focused in the composer. It is announced politely.

## 8. Settings (pushed from the avatar)

Settings is no tab. The avatar at the top left of every tab (Home, Chats, Marketplace, Search)
opens it as a screen on the signed-in stack (`/settings`, `src/app/(app)/settings.tsx`), with a
normal Back button to the tab you came from. Every link that opened Settings still works:
`router.push('/settings')`, a budget refusal's "View usage" (`dismissTo('/settings')`), the
first-run error report notice. The screens and rows are unchanged.

```
 ‹ Back        Settings (host)          inline title, inset-grouped
 ┌──────────────────────────────────┐
 │ (●) Alex Smith                   │  account row: avatar, name, email
 │     alex@acme.example.com        │
 └──────────────────────────────────┘
 WORKSPACE
 │ [LOGO] Acme Corp AI          ›   │  → /workspace sheet
 │        acme.example.com          │  host in system font
 │ Project            Marketing ›   │
 APPEARANCE
 │ Theme       System · Light · Dark│  segmented control (iOS) / M3 segmented button
 SECURITY
 │ Face ID lock            [on]     │  (policy may force on → disabled + footnote)
 │ Lock after         5 minutes ›   │  (server policy shown as read-only when set)
 OFFLINE & STORAGE
 │ Keep chats offline      [on]     │
 │ Clear offline data           ›   │
 ABOUT
 │ About Elitea AI            ›   │  Elitea mark, version, privacy, support (only there)
 ┌──────────────────────────────────┐
 │           Sign out               │  danger text; confirm sheet explains the wipe
 └──────────────────────────────────┘
```

- **Server-enforced policy rows** show "Set by Acme Corp AI" in a footnote. That text is
  the host or name, and it never comes from the pack's free-text fields.
- **Android:** M3 list items, with switches on the trailing edge and section headers in
  `accent` labelSmall (M3 style).

## 8a. Wikis (`/wikis`, `/wiki/[toolkitId]`, `/wiki/[toolkitId]/page`)

DeepWiki reading (#3994 L9), from a **Wikis** row in Settings (client contract 1.65 and a
project). Read only and online only: generating, editing and the wiki chat stay on web.

- **Wikis:** one row per wiki toolkit of the project (`listToolkitInstances` with
  `type=wikis`). Empty state: "No wikis yet".
- **Wiki:** **Version** chips, newest first, the newest "Latest · Dec 16, 14:02 · 1a2b3c4d";
  then the tree read from the manifest (version 3 titles, sections and order; version 2 keys):
  Overview, then a section per group. A failed page has a warning glyph and says so. The
  versions are the bucket's manifests that belong to the toolkit's repository, by the same
  filter as web (`@elitea/client-core/wiki`).
- **Page:** the title, then the Markdown. Citation markers become links (code lines on the
  code host at the wiki's commit, through the confirm-then-browser rule; a wiki page in the
  app) or code spans when no commit pins them. A `mermaid` block is drawn in a sandboxed
  WebView (Mermaid 13.0.0, the web app's version, bundled as an asset by
  `scripts/mermaid-asset.mjs` and inlined; `securityLevel: 'strict'`, a CSP that allows no
  source, no navigation); not drawn within 15 s it falls back to the source card with **View
  in the web app**. A `slug` param scrolls to its heading (web's slugger) and follows it while
  the page settles, until the person scrolls. A page the version does not hold shows "This
  page is not in this version" with **Show all pages**. **Previous** / **Next** walk the tree.

## 9. Workspaces & projects (`/workspace` sheet), and lock

```
 ─── (grabber)
 Workspace                                   title3
 ┌──────────────────────────────────┐
 │ [LOGO] Acme Corp AI           ✓  │  current; host on line 2
 │        acme.example.com          │
 └──────────────────────────────────┘
 PROJECTS
 │ (•) Personal                     │  radio list, selected = accent check
 │ ( ) Marketing                    │
 │ ( ) Engineering                  │
 ┌──────────────────────────────────┐
 │  Switch workspace…               │  tonal button → wipe-confirm sheet:
 └──────────────────────────────────┘  "This removes chats, offline data and
                                         sign-in for acme.example.com from this device."
```

- The MVP has one connected workspace. "Switch" therefore means disconnect, wipe, then
  Connect, following the existing wipe rules. The sheet makes that explicit, with a
  `danger` confirm.
- Detents are medium and large. On Android it is an M3 bottom sheet.

**Lock screen (`LockGate`):**
- the gradient ground
- the Elitea mark (96)
- "Elitea AI is locked" (title2)
- the workspace logo and host underneath (footnote)
- [Unlock with Face ID] / [Unlock with fingerprint] (filled pill).

**Privacy cover:** the same ground with only the Elitea mark and the logo, and no text from the
conversation.

---

## Platform checklist (applies to every screen)

- **Touch targets:** at least 44 pt (iOS) / 48 dp (Android). Every icon-only control has
  an `accessibilityLabel`, and toggles carry `accessibilityState`.
- **Text scales** with Dynamic Type and Android font scale. The layout switch is at 1.35
  (design-system §1.7).
- **Contrast:** every text pair proven ≥ 4.5 in both schemes. Brand accents are corrected
  before use (design-system §3.3).
- **Reduce motion, reduce transparency and increase contrast** are honoured (§1.3, §1.9,
  §3.4).
- **Native patterns:**
  - iOS: large titles, inset-grouped lists, form sheets, context menus, swipe actions,
    SF Symbols, native tabs (Liquid Glass on 26).
  - Android: M3 top app bars, navigation bar, bottom sheets, snackbars, ripple, Material
    Symbols Rounded, edge-to-edge, themed (monochrome) icon.
- **RTL:** layouts use `start`/`end`. Arrow glyphs mirror (`arrow.up.right` →
  auto-mirrored `arrow_outward`). Bubble sides swap.
- **Workspace host and logo** are visible on connect, sign-in, Home, Settings, the lock
  screen and approval cards. The Elitea mark never overlaps them.
