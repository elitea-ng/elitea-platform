import { render, screen } from '@testing-library/react-native';

import { ConversationRow } from '@/features/chats/ConversationRow';
import { SettingsList } from '@/features/settings/SettingsList';
import { gid } from '@/test/ids';

jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));
jest.mock('expo-clipboard', () => ({ setStringAsync: jest.fn(async () => true) }));

declare const __dirname: string;
const fs = require('fs') as { readFileSync(path: string, encoding: 'utf8'): string };
const path = require('path') as { join(...parts: string[]): string };
const read = (relative: string) => fs.readFileSync(path.join(__dirname, '../../app', relative), 'utf8');

/**
 * D2: the review screenshots came from __DEV__ fixtures that drew their own rows (avatars,
 * previews, a colour-only unread dot, a Face ID switch) — a list no user sees. Each preview now
 * renders the component its real screen renders.
 */
describe('design-tab previews draw the real screens’ components (D2)', () => {
  it.each([
    ['(app)/(tabs)/chats/index.tsx', 'design-tabs/chats/index.tsx', /<ConversationList\b/],
    ['../features/chats/useChatRowActions.tsx', 'design-tabs/chats/index.tsx', /<UndoToast\b/],
    ['(app)/(tabs)/chats/index.tsx', 'design-tabs/chats/index.tsx', /buildChatRows\(/],
    ['(app)/(tabs)/search/index.tsx', 'design-tabs/search/index.tsx', /<SearchView\b/],
    ['../features/search/useGlobalSearch.ts', 'design-tabs/search/index.tsx', /buildSearchRows\(/],
    ['(app)/(tabs)/chats/index.tsx', 'design-tabs/chats/index.tsx', /<WithMessageBar>/],
    ['(app)/(tabs)/discover/index.tsx', 'design-tabs/discover/index.tsx', /<WithMessageBar>/],
    ['(app)/(tabs)/(home)/index.tsx', 'design-tabs/home/index.tsx', /<WithMessageBar>/],
    ['(app)/(tabs)/chats/index.tsx', 'design-tabs/chats/index.tsx', /projectSwitcherOptions\(/],
    ['(app)/rename.tsx', 'design-rename.tsx', /<RenameView\b/],
    ['(app)/(tabs)/(home)/index.tsx', 'design-tabs/home/index.tsx', /<HomeView\b/],
    ['(app)/(tabs)/(home)/index.tsx', 'design-tabs/home/index.tsx', /homeHeaderOptions\(/],
    ['(app)/settings.tsx', 'design-settings.tsx', /<SettingsList\b/],
    ['(app)/(tabs)/discover/index.tsx', 'design-tabs/discover/index.tsx', /<DiscoverView\b/],
    ['(app)/(tabs)/discover/index.tsx', 'design-secondary/index.tsx', /<DiscoverView\b/],
    ['(app)/(tabs)/discover/index.tsx', 'design-tabs/discover/index.tsx', /<MyAgentsView\b/],
    ['(app)/my-agent/[id].tsx', 'design-secondary/index.tsx', /<EditAgentView\b/],
    ['(app)/discover/[id].tsx', 'design-secondary/agent.tsx', /<PublicAgentView\b/],
    ['(app)/notifications.tsx', 'design-secondary/index.tsx', /<NotificationsView\b/],
    ['(app)/memory.tsx', 'design-secondary/index.tsx', /<MemoryView\b/],
    ['(app)/devices.tsx', 'design-secondary/index.tsx', /<DevicesView\b/],
    ['(app)/about.tsx', 'design-secondary/index.tsx', /<AboutView\b/],
    ['(app)/(tabs)/chats/index.tsx', 'design-secondary/index.tsx', /OFFLINE_EMPTY\.title/],
    // The agent sheet opens at full height, Start chat in view (S5); the preview as the route.
    ['(app)/_layout.tsx', 'design-secondary/_layout.tsx', /sheetOptions\(design, 'detail'\)/],
    ['../features/chat/ThreadView.tsx', 'design-chat.tsx', /<ThreadLayout\b/],
    ['../features/chat/ThreadView.tsx', 'design-chat.tsx', /<PersistedMessage\b/],
    ['../features/chat/ThreadView.tsx', 'design-chat.tsx', /<LiveReply\b/],
    ['../features/chat/ThreadView.tsx', 'design-chat.tsx', /<AnswerActions\b/],
    ['../features/chat/ThreadView.tsx', 'design-chat.tsx', /<PauseCard\b/],
    ['../features/chat/ThreadView.tsx', 'design-chat.tsx', /<ChatEmptyState\b/],
    ['../features/chat/ThreadView.tsx', 'design-chat.tsx', /<Composer\b/],
  ])('%s and %s both use %p', (real, preview, pattern) => {
    expect(read(real)).toMatch(pattern);
    expect(read(preview)).toMatch(pattern);
  });

  it('the preview tab bar has the same tabs, labels and symbols as the real one (EH-9)', () => {
    const triggers = (source: string) =>
      [...source.matchAll(/<NativeTabs\.Trigger name="([^"]+)"([^>]*)>[\s\S]*?<NativeTabs\.Trigger\.Label>([^<]+)<[\s\S]*?sf=(\{[^}]+\}|"[^"]+")/g)].map(
        ([, name, attributes, label, sf]) => [name.replace(/^\((.*)\)$/, '$1'), attributes.trim(), label, sf],
      );
    const real = triggers(read('(app)/(tabs)/_layout.tsx'));
    expect(real.map(([name]) => name)).toEqual(['home', 'chats', 'discover', 'search']);
    expect(triggers(read('design-tabs/_layout.tsx'))).toEqual(real);
  });

  it('the preview tab bar has the same accessory and the same search role as the real one', () => {
    for (const file of ['(app)/(tabs)/_layout.tsx', 'design-tabs/_layout.tsx']) {
      const source = read(file);
      expect(source).toMatch(/<NativeTabs\.Trigger name="search" role="search">/);
      expect(source).toMatch(/<NativeTabs\.BottomAccessory>\s*<MessageAccessoryContent \/>/);
      expect(source).toMatch(/bottomAccessoryHidden: onSearch/);
    }
  });

  it('the Chats preview draws no avatar, preview line or unread dot of its own', () => {
    expect(read('design-tabs/chats/index.tsx')).not.toMatch(/<Avatar\b|unread|preview:|subtitle=/);
  });

  it('a conversation row reads its title and age', async () => {
    await render(<ConversationRow title="" age="Yesterday" onPress={() => {}} />);
    expect(screen.getByRole('button', { name: 'Untitled conversation, Yesterday' })).toBeTruthy();
  });

  it('the Settings list shows the project by name, the way the screen does, with no Face ID row', async () => {
    await render(
      <SettingsList
        serverOrigin="https://acme.example.com"
        logoMark={null}
        projectId={gid(42)}
        projectName="Northwind Team"
        onProject={() => {}}
        workspaceCount={1}
        developerSignIn={false}
        scheme="system"
        onSchemeChange={() => {}}
        lockText="When the app starts"
        screenshotsAllowed={false}
        securityFooter="Security settings: set by the workspace"
        onSwitchWorkspace={() => {}}
        onAbout={() => {}}
        onLogOut={() => {}}
      />,
    );
    // The project by its NAME, never its internal id ("Project #90504").
    expect(screen.getByText('Northwind Team')).toBeTruthy();
    expect(screen.queryByText(/#42/)).toBeNull();
    expect(screen.getByText('acme.example.com')).toBeTruthy();
    expect(screen.queryByText('Face ID')).toBeNull();
    expect(screen.queryByText('Memory')).toBeNull();
  });
});
