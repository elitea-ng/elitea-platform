import type { ComponentProps, ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Skeleton from '@mui/material/Skeleton';
import type { SxProps, Theme } from '@mui/material/styles';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { expect, waitFor, within } from 'storybook/test';

import { NewChatInput } from '@/features/chat-input';
import { ApplicationAnswer, UserMessage, type ChatMessage } from '@/features/chat-messages';
import { productName } from '@/shared/brand';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BrandLogoMark } from '@/shared/ui/brand-logo';
import { CONVERSATION_COLUMN } from '@/shared/ui/conversation-column';
import { EmptyState } from '@/shared/ui/empty-state';
import { FormSection } from '@/shared/ui/form-section';
import { CloseIcon } from '@/shared/ui/icons/close-icon';
import { ListRow, ListRows } from '@/shared/ui/list-row';
import { usePageCrumbs } from '@/shared/ui/page-chrome';
import { SidePanelTab } from '@/shared/ui/side-panel';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';
import { StoryShell, type StoryShellProps } from '@/test/StoryShell';
import { PlusChatButton, SendButton } from '@/widgets/chat';
import { LLMModelSelector } from '@/widgets/llm-model-selector';

import { WorkPageTemplate, type WorkPageTemplateProps } from '..';

/*
 * The data is props: no mocked server. The messages and the message input are
 * the chat's own components (`features/chat-messages`, `features/chat-input`),
 * and the visible copy is the one of today's chat (`src/shared/i18n/en.json`).
 */
const noop = (): void => undefined;

const messagesSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, margin: 0, padding: 0, listStyle: 'none' };
const greetingSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 1.5, paddingBottom: 3 };
const editorPanelSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  height: '100%',
  overflow: 'hidden',
  border: `1px solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusLg,
});
// The top space is for the label on the first field's edge.
const editorFieldsSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, paddingTop: 1 };
const editorTitleSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const editorHeaderSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  paddingY: 1,
  paddingX: 2,
  borderBottom: `1px solid ${theme.vars.palette.role.border}`,
});

const CONVERSATION = 'Quarterly report outline';

function message(id: string, role: 'user' | 'assistant', content: string): ChatMessage {
  return { id, role, name: role === 'user' ? 'Aisha Rahman' : 'Report writer', content, createdAt: '2026-12-01T09:30:00Z' };
}

const MESSAGES: readonly ChatMessage[] = [
  message('1', 'user', 'Draft an outline for the quarterly report. The readers are the delivery leads.'),
  message(
    '2',
    'assistant',
    'Here is an outline in four parts:\n\n1. **Results of the quarter** against the plan\n2. **Delivery**: what shipped and what moved\n3. **Risks** and who works on each one\n4. **Next quarter**: goals and the people they need',
  ),
  message('3', 'user', 'Make the risks part shorter and add a table of the open risks.'),
  message(
    '4',
    'assistant',
    'The risks part is now one paragraph and a table:\n\n| Risk | Owner | Due |\n| --- | --- | --- |\n| Late access to the test data | Mei Lin | 12 January |\n| Two open positions in the team | Tomás Herrera | 20 January |',
  ),
];

/** More messages than the page is high. */
const MANY = Array.from({ length: 30 }, (_, index) =>
  message(String(index), index % 2 === 0 ? 'user' : 'assistant', `Message ${index + 1}`),
);

function Messages({ items }: { readonly items: readonly ChatMessage[] }): ReactNode {
  return (
    <Box component="ul" aria-label="Messages" sx={messagesSx}>
      {items.map((item) => (
        <Box component="li" key={item.id}>
          {item.role === 'user' ? (
            <UserMessage message={item} messageId={item.id} isOwn />
          ) : (
            <ApplicationAnswer answer={item} messageId={item.id} author={{ participantName: 'Report writer' }} />
          )}
        </Box>
      ))}
    </Box>
  );
}

/** An open conversation names itself in the shell's title row (`ChatParticipantsPanel.tsx`). */
function Conversation({ children }: { readonly children: ReactNode }): ReactNode {
  usePageCrumbs([{ label: CONVERSATION }]);
  return children;
}

const MODEL = { id: '1', name: 'claude-sonnet', display_name: 'Claude Sonnet' };

type InputProps = ComponentProps<typeof NewChatInput>;

const agentEditor: InputProps['agentEditor'] = {
  activeParticipant: undefined,
  activeParticipantDetails: undefined,
  onSelectVersion: noop,
  variables: [],
  onChangeVariables: noop,
};

const inputSlots: InputProps['slots'] = {
  attachmentButton: <PlusChatButton />,
  modelSelector: <LLMModelSelector models={[MODEL]} selectedModel={MODEL} onSelectModel={noop} />,
  sendControl: ({ question, disabledSend, onSend }) => (
    <SendButton question={question} disabledSend={disabledSend} onSend={onSend} />
  ),
};

/** `ready`: the person can type. While the conversation loads, the input is off. */
function composer({ ready }: { readonly ready: boolean } = { ready: true }): ReactNode {
  return (
    <NewChatInput
      agentEditor={agentEditor}
      slots={inputSlots}
      state={{ disabledInput: !ready, disabledSend: !ready }}
      content={{ placeholder: 'Type your message...' }}
    />
  );
}

/** What a new chat shows above its input (`ChatEmptyGreeting.tsx`). */
const greeting = (
  <Box sx={greetingSx}>
    <BrandLogoMark style={{ width: '3.5rem', height: '3.5rem' }} />
    <Typography component="p" variant="headingLarge" sx={{ color: 'role.text', textAlign: 'center' }}>
      Hello, Aisha!
    </Typography>
    <Typography component="p" variant="headingMedium" sx={{ color: 'role.textMuted', textAlign: 'center' }}>
      What can I do for you today?
    </Typography>
  </Box>
);

// A component, because the brand pack is served when the story renders, not when this file loads.
function LocalWorkAlert(): ReactNode {
  return (
    <Alert severity="info">
      This thread works on files on your computer. To continue it, open the thread in the {productName()} desktop app on that computer.
    </Alert>
  );
}

/** Why a chat cannot be opened (`processes/chat/ui/ChatAddressGate.tsx`). */
function ChatNotice({ title, description, action }: { readonly title: string; readonly description: string; readonly action: ReactNode }): ReactNode {
  return (
    <Box role="alert">
      <EmptyState title={title} description={description} actions={action} />
    </Box>
  );
}

const PARTICIPANTS = [
  { name: 'Report writer', role: 'Agent' },
  { name: 'Aisha Rahman', role: 'Person' },
  { name: 'Mei Lin', role: 'Person' },
] as const;

/** The Conversation tab the chat puts in the shell's panel. */
const conversationPanel = (
  <SidePanelTab id="conversation" title="Conversation" subject={CONVERSATION}>
    <Box sx={{ padding: 2 }}>
      <Typography component="h2" variant="headingSmall" sx={{ color: 'role.text', paddingBottom: 1 }}>
        Participants
      </Typography>
      <ListRows aria-label="Participants">
        {PARTICIPANTS.map(({ name, role }) => (
          <ListRow key={name} primary={name} secondary={role} />
        ))}
      </ListRows>
    </Box>
  </SidePanelTab>
);

/** The frame of the editor the chat opens beside itself (`processes/chat/ui/EditorShell.tsx`). */
const agentPanel = (
  <Box component="section" aria-label="Report writer" sx={editorPanelSx}>
    <Box sx={editorHeaderSx}>
      <Box sx={editorTitleSx}>
        <IconButton size="small" aria-label="Close editor">
          <CloseIcon width={16} height={16} />
        </IconButton>
        <Typography component="h2" variant="headingSmall" sx={{ color: 'role.text' }}>
          Report writer
        </Typography>
      </Box>
      <BaseBtn variant="special">Save</BaseBtn>
    </Box>
    <Box sx={{ padding: 2, overflow: 'auto' }}>
      <FormSection title="General" headingLevel={3}>
        <Box sx={editorFieldsSx}>
          <TextField size="small" label="Name" defaultValue="Report writer" />
          <TextField
            size="small"
            label="Instructions"
            multiline
            minRows={6}
            defaultValue="Write short reports for delivery leads. Start with the result, then the risks."
          />
        </Box>
      </FormSection>
    </Box>
  </Box>
);

const conversationPage = { composer: composer(), sidePanel: conversationPanel } satisfies Partial<WorkPageTemplateProps>;

interface PageState {
  readonly page: WorkPageTemplateProps;
  readonly shell: Omit<StoryShellProps, 'children'>;
  readonly heading: string;
}

const CHAT = { path: '/chat/12' } as const;
const OPEN_CHAT = { shell: CHAT, heading: CONVERSATION } as const;

/** The line of `features/agent-monitoring/ui/MonitoringChatNotice.tsx`. */
const FOOTNOTE = 'This project may score agent answers from chat history. Contact and payment data is masked first, names are not.';

/** What the page gives each zone, per state. */
const STATES = {
  data: {
    ...OPEN_CHAT,
    page: { ...conversationPage, children: <Conversation><Messages items={MESSAGES} /></Conversation> },
  },
  newChat: { shell: { path: '/chat' }, heading: 'Chats', page: { centered: true, composer: composer(), children: greeting } },
  footnote: {
    shell: { path: '/chat' },
    heading: 'Chats',
    page: {
      centered: true,
      composer: composer(),
      footnote: (
        <Typography component="p" variant="bodySmall" align="center" sx={{ paddingX: 2, paddingBottom: 1, color: 'role.text' }}>
          {FOOTNOTE}
        </Typography>
      ),
      children: greeting,
    },
  },
  sidePanelOpen: {
    ...OPEN_CHAT,
    shell: { ...CHAT, sidePanelOpen: true },
    page: { ...conversationPage, children: <Conversation><Messages items={MESSAGES} /></Conversation> },
  },
  editorOpen: {
    ...OPEN_CHAT,
    page: { ...conversationPage, editor: agentPanel, children: <Conversation><Messages items={MESSAGES} /></Conversation> },
  },
  readOnly: {
    ...OPEN_CHAT,
    page: {
      sidePanel: conversationPanel,
      notice: (
        <Typography variant="bodySmall" sx={{ paddingX: 2, paddingTop: 1, color: 'role.text' }}>
          Forked from Quarterly report, first draft
        </Typography>
      ),
      composer: <LocalWorkAlert />,
      children: <Conversation><Messages items={MESSAGES} /></Conversation>,
    },
  },
  long: { ...OPEN_CHAT, page: { ...conversationPage, children: <Conversation><Messages items={MANY} /></Conversation> } },
  loading: {
    shell: CHAT,
    heading: 'Chats',
    page: {
      composer: composer({ ready: false }),
      children: (
        <Box component="output" aria-label="Loading messages" sx={messagesSx}>
          {[1, 2, 3].map((row) => (
            <Skeleton key={row} animation="wave" variant="rounded" sx={{ width: '100%', height: '3rem' }} />
          ))}
        </Box>
      ),
    },
  },
  error: {
    shell: CHAT,
    heading: 'Chats',
    page: {
      centered: true,
      children: (
        <ChatNotice
          title="The chat could not be opened"
          description="Check your connection and try again."
          action={<BaseBtn variant="secondary">Try again</BaseBtn>}
        />
      ),
    },
  },
  noAccess: {
    shell: CHAT,
    heading: 'Chats',
    page: {
      centered: true,
      children: (
        <ChatNotice
          title="This chat is not available"
          description="It was deleted, it is in another project, or you do not have access to it."
          action={<BaseBtn variant="secondary">New chat</BaseBtn>}
        />
      ),
    },
  },
} satisfies Record<string, PageState>;

/** Windows where the page has another layout, or less room than its content. */
const WINDOWS = {
  low: { name: 'Low window', styles: { width: '1200px', height: '320px' } },
  narrow: { name: 'Narrow window', styles: { width: '600px', height: '900px' } },
};

type StateName = keyof typeof STATES;
type VariantName = keyof typeof STORY_VARIANTS;

const input = (canvasElement: HTMLElement): HTMLElement => within(canvasElement).getByPlaceholderText('Type your message...');

/** Where the page starts: under the shell's title row. */
const titleRowBottom = (canvasElement: HTMLElement): number =>
  within(canvasElement).getByRole('main').firstElementChild?.getBoundingClientRect().bottom ?? 0;

/** The messages and the input take the same column, so the input starts and ends where they do. */
async function expectOneColumn(canvasElement: HTMLElement): Promise<void> {
  const messages = within(canvasElement).getByRole('list', { name: 'Messages' }).getBoundingClientRect();
  const field = input(canvasElement).getBoundingClientRect();
  const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
  await expect(messages.width).toBeLessThanOrEqual(Number.parseFloat(CONVERSATION_COLUMN.maxWidth) * rem);
  for (const inset of [field.left - messages.left, messages.right - field.right]) {
    await expect(inset).toBeGreaterThanOrEqual(0);
    // The input's own border and padding.
    await expect(inset).toBeLessThan(64);
  }
}

/** The input is at the bottom of the window: under its last row, the model picker, there is only its own space and the page's. */
async function expectInputAtBottom(canvasElement: HTMLElement): Promise<void> {
  const { bottom } = within(canvasElement).getByText(MODEL.display_name).getBoundingClientRect();
  await expect(bottom).toBeLessThanOrEqual(window.innerHeight);
  await expect(bottom).toBeGreaterThan(window.innerHeight - 64);
}

/** The greeting and the input are one block, with the same space above it and under it, down to `bottom`. */
async function expectNewChatInMiddle(canvasElement: HTMLElement, bottom: number): Promise<void> {
  const canvas = within(canvasElement);
  const greetingBlock = canvas.getByText('Hello, Aisha!').parentElement?.getBoundingClientRect();
  // Today's space between them: 4 steps and 1, 6px each in the compact variant.
  await expect(input(canvasElement).getBoundingClientRect().top - (greetingBlock?.bottom ?? 0)).toBeGreaterThanOrEqual(5 * 6);
  const above = (greetingBlock?.top ?? 0) - titleRowBottom(canvasElement);
  // The model picker is the last row of the input.
  const under = bottom - canvas.getByText(MODEL.display_name).getBoundingClientRect().bottom;
  await expect(above).toBeGreaterThan(0);
  // The block's own space is not the same at its top and its bottom.
  await expect(Math.abs(above - under)).toBeLessThanOrEqual(32);
}

/** In place of the conversation, in the middle of the page: the reason and a way out, and no input. */
async function expectNotice(canvasElement: HTMLElement, title: string, action: string): Promise<void> {
  const canvas = within(canvasElement);
  const notice = canvas.getByRole('alert');
  await expect(notice).toHaveTextContent(title);
  await expect(within(notice).getByRole('button', { name: action })).toBeInTheDocument();
  await expect(canvas.queryByPlaceholderText('Type your message...')).toBeNull();
  const { top, bottom } = notice.getBoundingClientRect();
  const above = top - titleRowBottom(canvasElement);
  await expect(Math.abs(above - (window.innerHeight - bottom))).toBeLessThanOrEqual(2);
}

/** What each state shows, so a story fails when its zone is lost. */
const SHOWN: Record<StateName, (canvasElement: HTMLElement) => Promise<void>> = {
  data: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('table')).toBeInTheDocument();
    await expectOneColumn(canvasElement);
    await expectInputAtBottom(canvasElement);
    await expect(canvas.getByRole('button', { name: 'Show side panel' })).toBeInTheDocument();
  },
  newChat: async (canvasElement) => {
    await expectNewChatInMiddle(canvasElement, window.innerHeight);
  },
  footnote: async (canvasElement) => {
    const line = within(canvasElement).getByText(FOOTNOTE).getBoundingClientRect();
    // The line ends the page: under it there is only the page's own space, 2 steps.
    await expect(Math.abs(window.innerHeight - 2 * 8 - line.bottom)).toBeLessThanOrEqual(1);
    await expectNewChatInMiddle(canvasElement, line.top);
  },
  sidePanelOpen: async (canvasElement) => {
    const panel = within(await within(canvasElement).findByRole('complementary', { name: 'Side panel' }));
    await expect(within(panel.getByRole('list', { name: 'Participants' })).getAllByRole('listitem')).toHaveLength(3);
    await expectOneColumn(canvasElement);
  },
  editorOpen: async (canvasElement) => {
    const canvas = within(canvasElement);
    const editor = canvas.getByRole('region', { name: 'Report writer' }).getBoundingClientRect();
    await expect(editor.width).toBeGreaterThan(0);
    await expect(editor.bottom).toBeLessThanOrEqual(window.innerHeight);
    const messages = canvas.getByRole('list', { name: 'Messages' }).getBoundingClientRect();
    await expect(messages.width).toBeGreaterThan(0);
    await expect(messages.right <= editor.left || editor.right <= messages.left).toBe(true);
  },
  readOnly: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Forked from Quarterly report, first draft')).toBeInTheDocument();
    await expect(canvas.getByRole('alert')).toHaveTextContent(`open the thread in the ${productName()} desktop app`);
    await expect(canvas.queryByPlaceholderText('Type your message...')).toBeNull();
  },
  long: async (canvasElement) => {
    const last = within(canvasElement).getByText('Message 30');
    await expect(last.getBoundingClientRect().top).toBeGreaterThan(window.innerHeight);
    last.scrollIntoView({ block: 'end' });
    await waitFor(() => expect(last.getBoundingClientRect().bottom).toBeLessThanOrEqual(input(canvasElement).getBoundingClientRect().top));
    // The messages scrolled above the input: the input did not move.
    await expectInputAtBottom(canvasElement);
  },
  loading: async (canvasElement) => {
    await expect(within(canvasElement).getByRole('status', { name: 'Loading messages' })).toBeInTheDocument();
    await expect(input(canvasElement)).toBeDisabled();
    await expectInputAtBottom(canvasElement);
  },
  error: async (canvasElement) => {
    await expectNotice(canvasElement, 'The chat could not be opened', 'Try again');
  },
  noAccess: async (canvasElement) => {
    await expectNotice(canvasElement, 'This chat is not available', 'New chat');
  },
};

const meta = {
  title: 'widgets/page-templates/WorkPageTemplate',
  component: WorkPageTemplate,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof WorkPageTemplate>;

export default meta;
type Story = StoryObj<typeof meta>;

/** A new chat in a window lower than the greeting and the input: the page scrolls from the one to the other. */
async function expectNewChatScrolls(canvasElement: HTMLElement): Promise<void> {
  const greetingBlock = within(canvasElement).getByText('Hello, Aisha!').parentElement;
  await expect(greetingBlock?.getBoundingClientRect().top).toBeGreaterThanOrEqual(titleRowBottom(canvasElement));
  // The model picker is the last row of the input.
  const lastRow = within(canvasElement).getByText(MODEL.display_name);
  await expect(lastRow.getBoundingClientRect().bottom).toBeGreaterThan(window.innerHeight);
  lastRow.scrollIntoView({ block: 'end' });
  await waitFor(() => expect(lastRow.getBoundingClientRect().bottom).toBeLessThanOrEqual(window.innerHeight));
  await expect(greetingBlock?.getBoundingClientRect().top).toBeLessThan(titleRowBottom(canvasElement));
}

/** A narrow window shows the editor alone, with the same space on both sides. */
async function expectEditorAlone(canvasElement: HTMLElement): Promise<void> {
  const canvas = within(canvasElement);
  const { left, right } = canvas.getByRole('region', { name: 'Report writer' }).getBoundingClientRect();
  await expect(Math.abs(left - (window.innerWidth - right))).toBeLessThanOrEqual(1);
  await expect(canvas.queryByRole('list', { name: 'Messages' })).toBeNull();
}

function story(state: StateName, variant: VariantName, shown = SHOWN[state]): Story {
  const { page, shell, heading }: PageState = STATES[state];
  // The chat's parts ask for a query client. This one sends nothing, and each story has its own.
  const queryClient = new QueryClient({ defaultOptions: { queries: { enabled: false, retry: false } } });
  return {
    args: page,
    decorators: [
      (Page) => (
        <QueryClientProvider client={queryClient}>
          <StoryShell {...shell}>
            <Page />
          </StoryShell>
        </QueryClientProvider>
      ),
    ],
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      // The shell names the page; the template draws no heading of its own.
      await waitFor(() => expect(canvas.getByRole('heading', { level: 1 }).textContent).toBe(heading));
      await shown(canvasElement);
      await expectVariant(canvasElement, STORY_VARIANTS[variant]);
    },
  };
}

export const DataDark = story('data', 'dark');
export const DataLight = story('data', 'light');
export const DataForeignBrand = story('data', 'foreign');
export const DataRightToLeft = story('data', 'rtl');
export const DataCompact = story('data', 'compact');

export const NewChatDark = story('newChat', 'dark');
export const NewChatLight = story('newChat', 'light');
export const NewChatForeignBrand = story('newChat', 'foreign');
export const NewChatRightToLeft = story('newChat', 'rtl');
export const NewChatCompact = story('newChat', 'compact');

export const SidePanelOpenDark = story('sidePanelOpen', 'dark');
export const SidePanelOpenLight = story('sidePanelOpen', 'light');
export const SidePanelOpenForeignBrand = story('sidePanelOpen', 'foreign');
export const SidePanelOpenRightToLeft = story('sidePanelOpen', 'rtl');
export const SidePanelOpenCompact = story('sidePanelOpen', 'compact');

export const EditorOpenDark = story('editorOpen', 'dark');
export const EditorOpenLight = story('editorOpen', 'light');
export const EditorOpenForeignBrand = story('editorOpen', 'foreign');
export const EditorOpenRightToLeft = story('editorOpen', 'rtl');
export const EditorOpenCompact = story('editorOpen', 'compact');

export const ReadOnlyDark = story('readOnly', 'dark');
export const ReadOnlyLight = story('readOnly', 'light');
export const ReadOnlyForeignBrand = story('readOnly', 'foreign');
export const ReadOnlyRightToLeft = story('readOnly', 'rtl');
export const ReadOnlyCompact = story('readOnly', 'compact');

export const LoadingDark = story('loading', 'dark');
export const LoadingLight = story('loading', 'light');
export const LoadingForeignBrand = story('loading', 'foreign');
export const LoadingRightToLeft = story('loading', 'rtl');
export const LoadingCompact = story('loading', 'compact');

export const ErrorDark = story('error', 'dark');
export const ErrorLight = story('error', 'light');
export const ErrorForeignBrand = story('error', 'foreign');
export const ErrorRightToLeft = story('error', 'rtl');
export const ErrorCompact = story('error', 'compact');

export const NoAccessDark = story('noAccess', 'dark');
export const NoAccessLight = story('noAccess', 'light');
export const NoAccessForeignBrand = story('noAccess', 'foreign');
export const NoAccessRightToLeft = story('noAccess', 'rtl');
export const NoAccessCompact = story('noAccess', 'compact');

export const LongDark = story('long', 'dark');
export const FootnoteDark = story('footnote', 'dark');

function inWindow(name: keyof typeof WINDOWS, base: Story): Story {
  return { ...base, globals: { ...base.globals, viewport: { value: name } }, parameters: { viewport: { options: WINDOWS } } };
}

export const NewChatLowWindow = inWindow('low', story('newChat', 'dark', expectNewChatScrolls));
export const EditorOpenNarrowWindow = inWindow('narrow', story('editorOpen', 'dark', expectEditorAlone));
