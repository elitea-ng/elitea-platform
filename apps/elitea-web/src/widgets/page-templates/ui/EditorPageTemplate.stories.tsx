import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import CircularProgress from '@mui/material/CircularProgress';
import type { SxProps, Theme } from '@mui/material/styles';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { expect, userEvent, waitFor, within } from 'storybook/test';

import { CreateApplicationTabBar } from '@/entities/application-form';
import { AgentPipelineVersionSelector } from '@/features/agents';
import { ApplicationAnswer, UserMessage, type ChatMessage } from '@/features/chat-messages';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { EmptyState } from '@/shared/ui/empty-state';
import { FormFields, FormSection } from '@/shared/ui/form-section';
import { usePageCrumbs } from '@/shared/ui/page-chrome';
import { SingleSelect } from '@/shared/ui/SingleSelect';
import { StoryChatInput } from '@/test/StoryChatInput';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';
import { StoryShell, type StoryShellProps } from '@/test/StoryShell';

import { EditorPageTemplate, type EditorPageTemplateProps } from '..';

/*
 * The data is props: no mocked server. The visible copy is the one of today's
 * editors (`src/shared/i18n/en.json`): the agent with its test chat
 * (`pages/agents/EditApplication.tsx`), a new agent
 * (`pages/agents/CreateApplication.tsx`) and a toolkit with its tool run
 * (`pages/toolkits/EditToolkit.tsx`).
 */
const noop = (): void => undefined;

const AGENT = 'Release notes writer';
const TOOLKIT = 'Design system repository';

const sectionsSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 4 };
// The top space is for the label on the first field's edge.
const fieldsSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, paddingTop: 1 };
const actionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const stripSx: SxProps<Theme> = { borderBottom: 1, borderColor: 'divider', marginBottom: 2 };
const centreSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', justifyContent: 'center', height: '100%' };
const paneSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  height: '100%',
  boxSizing: 'border-box',
  overflow: 'hidden',
  border: `1px solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusLg,
});
const paneHeaderSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, paddingX: 1.5, paddingY: 1 };
const messagesSx: SxProps<Theme> = {
  flex: 1,
  minHeight: 0,
  overflowY: 'auto',
  display: 'flex',
  flexDirection: 'column',
  gap: 2,
  margin: 0,
  padding: 1.5,
  listStyle: 'none',
};

/** The page names itself in the shell's title row, after its section. */
function Named({ name, children }: { readonly name: string; readonly children: ReactNode }): ReactNode {
  usePageCrumbs([{ label: name }]);
  return children;
}

interface AgentFormProps {
  readonly empty?: boolean;
  readonly disabled?: boolean;
  /** How many times the Run caps section stands under the form, for a form higher than the page. */
  readonly caps?: number;
}

const RUN_CAPS = ['Tool calls per run', 'Model turns per run', 'Records read per run', 'Spend per run (USD)'] as const;

function AgentForm({ empty = false, disabled = false, caps = 1 }: AgentFormProps): ReactNode {
  return (
    <Box sx={sectionsSx}>
      <FormSection title="General" headingLevel={2}>
        <Box sx={fieldsSx}>
          <TextField
            size="small"
            label="Name"
            required
            disabled={disabled}
            defaultValue={empty ? '' : AGENT}
          />
          <TextField
            size="small"
            label="Description"
            required
            disabled={disabled}
            defaultValue={empty ? '' : 'Turns the list of merged changes into release notes for users.'}
          />
          <TextField
            size="small"
            label="Instructions"
            multiline
            minRows={6}
            disabled={disabled}
            defaultValue={empty ? '' : 'Write release notes for people who use the product. Group the changes by area. Start with what a person can do now.'}
          />
        </Box>
      </FormSection>
      {Array.from({ length: caps }, (_, index) => (
        <FormSection
          key={index}
          title={index === 0 ? 'Run caps' : `Run caps ${index + 1}`}
          description="Limits on one run of this agent. Each lowers the platform cap for the agent's risk tier."
          headingLevel={2}
        >
          <FormFields>
            {RUN_CAPS.map((label) => (
              <TextField key={label} size="small" label={label} disabled={disabled} helperText="Empty keeps the platform cap." />
            ))}
          </FormFields>
        </FormSection>
      ))}
    </Box>
  );
}

const AGENT_SECTIONS = ['Configuration', 'Persona', 'Evaluation', 'Memory', 'History'] as const;

/** The agent's own strip of sections stands over the form, beside the chat (`EditApplicationEditorTabs.tsx`). */
function AgentSections({ children }: { readonly children: ReactNode }): ReactNode {
  return (
    <Named name={AGENT}>
      <Box data-testid="form-strip" sx={stripSx}>
        <BaseTabs value="Configuration" onChange={noop} aria-label="Agent editor sections" variant="scrollable" scrollButtons="auto">
          {AGENT_SECTIONS.map((label) => (
            <BaseTab key={label} value={label} label={label} />
          ))}
        </BaseTabs>
      </Box>
      {children}
    </Named>
  );
}

function message(id: string, role: 'user' | 'assistant', content: string): ChatMessage {
  return { id, role, name: role === 'user' ? 'Aisha Rahman' : AGENT, content, createdAt: '2026-12-01T09:30:00Z' };
}

const QUESTION = message('1', 'user', 'Write the notes for release 7.6.');
const ANSWER = message('2', 'assistant', '**What you can do now**\n\n- Fork a chat from any message.\n- See the default model first in the model picker.');

/** The frame of the agent's test chat (`pages/agents/ui/AgentTestChat.tsx`). */
const testChat = (
  <Box component="section" aria-label="Chat with this agent" sx={paneSx}>
    <Box sx={paneHeaderSx}>
      <Typography variant="subtitle" component="h2">
        Chat with this agent
      </Typography>
      <Button size="small">Clear chat</Button>
    </Box>
    <Box component="ul" aria-label="Messages" sx={messagesSx}>
      <li>
        <UserMessage message={QUESTION} messageId={QUESTION.id} isOwn />
      </li>
      <li>
        <ApplicationAnswer answer={ANSWER} messageId={ANSWER.id} author={{ participantName: AGENT }} />
      </li>
    </Box>
    <Box sx={{ padding: 1.5 }}>
      <StoryChatInput />
    </Box>
  </Box>
);

const BASE_VERSION_ID = '00000001-0000-4000-8001-000000000000';
const CURRENT_VERSION_ID = '00000002-0000-4000-8001-000000000000';
const VERSIONS = [
  { id: BASE_VERSION_ID, name: 'base' },
  { id: CURRENT_VERSION_ID, name: 'v2' },
];

const versionSelector = (
  <AgentPipelineVersionSelector versions={VERSIONS} applicationVersionId={CURRENT_VERSION_ID} defaultVersionId={BASE_VERSION_ID} onSelectVersion={noop} />
);

const editActions = (
  <Box sx={actionsSx}>
    {versionSelector}
    <CreateApplicationTabBar variant="edit" onSave={noop} onCancel={noop} canSave />
  </Box>
);

const agentPage = {
  actions: editActions,
  testPane: testChat,
  children: <AgentSections><AgentForm /></AgentSections>,
} satisfies EditorPageTemplateProps;

const TOOL_OPTIONS = [{ value: 'list_branches', label: 'list_branches' }];

/** The frame of a toolkit's tool run (`features/toolkits/ui/test-tools/TestToolPane.tsx`), after a run. */
const toolRun = (
  <Box component="section" aria-label="Tool run" sx={paneSx}>
    <Box sx={{ ...fieldsSx, padding: 2 }}>
      <SingleSelect label="Tool" value="list_branches" options={TOOL_OPTIONS} onChange={noop} />
      <Box>
        <BaseBtn variant="special">Run tool</BaseBtn>
      </Box>
      <Typography variant="bodyMedium">The tool ran and returned:</Typography>
      <Typography variant="bodySmall" component="pre" sx={{ margin: 0, whiteSpace: 'pre-wrap' }}>
        {'main\nrelease/7.6\nfeat/page-templates'}
      </Typography>
    </Box>
  </Box>
);

const toolkitPage = {
  tabs: {
    items: [
      { value: 'configuration', label: 'Configuration' },
      { value: 'indexes', label: 'Indexes' },
    ],
    selectedIndex: 0,
    onChange: noop,
    ariaLabel: TOOLKIT,
  },
  testPaneSize: 'wide',
  actions: <CreateApplicationTabBar variant="edit" onSave={noop} onCancel={noop} canSave />,
} satisfies Partial<EditorPageTemplateProps>;

interface PageState {
  readonly page: EditorPageTemplateProps;
  readonly shell: Omit<StoryShellProps, 'children'>;
  readonly heading: string;
}

const AGENT_SHELL = { shell: { path: '/agents/all/12' }, heading: AGENT } as const;
const TOOLKIT_SHELL = { shell: { path: '/toolkits/all/7' }, heading: TOOLKIT } as const;

/** What the page gives each zone, per state. */
const STATES = {
  data: { ...AGENT_SHELL, page: agentPage },
  newEntity: {
    shell: { path: '/agents/create' },
    heading: 'New Agent',
    page: {
      actions: <CreateApplicationTabBar onSave={noop} onCancel={noop} canSave={false} />,
      children: <Named name="New Agent"><AgentForm empty /></Named>,
    },
  },
  widePane: {
    ...TOOLKIT_SHELL,
    page: {
      ...toolkitPage,
      testPane: toolRun,
      children: (
        <Named name={TOOLKIT}>
          <Box sx={fieldsSx}>
            <TextField size="small" label="Toolkit Name" required defaultValue={TOOLKIT} />
            <TextField size="small" label="Description" multiline minRows={3} defaultValue="Reads branches and files of the design system." />
          </Box>
        </Named>
      ),
    },
  },
  loading: {
    ...TOOLKIT_SHELL,
    page: {
      ...toolkitPage,
      actions: <CreateApplicationTabBar variant="edit" onSave={noop} onCancel={noop} canSave={false} cancelDisabled />,
      children: (
        <Named name={TOOLKIT}>
          <Box sx={centreSx}>
            <CircularProgress aria-label="Loading toolkit" />
          </Box>
        </Named>
      ),
    },
  },
  saveError: {
    ...AGENT_SHELL,
    page: {
      ...agentPage,
      notices: <Alert severity="error">Failed to save your changes.</Alert>,
    },
  },
  notFound: {
    shell: { path: '/agents/all/12' },
    heading: 'Agent',
    page: {
      children: (
        <Named name="Agent">
          <Box sx={centreSx}>
            <EmptyState title="Agent not found" description="This agent no longer exists." />
          </Box>
        </Named>
      ),
    },
  },
  // A person who may only read the agent keeps the version and the form, and has no run caps, no Save and no chat.
  readOnly: {
    ...AGENT_SHELL,
    page: { actions: versionSelector, children: <AgentSections><AgentForm disabled caps={0} /></AgentSections> },
  },
  long: { ...AGENT_SHELL, page: { ...agentPage, children: <AgentSections><AgentForm caps={8} /></AgentSections> } },
} satisfies Record<string, PageState>;

const WINDOWS = {
  narrow: { name: 'Narrow window', styles: { width: '600px', height: '900px' } },
  medium: { name: 'Medium window', styles: { width: '1000px', height: '900px' } },
};

type StateName = keyof typeof STATES;
type VariantName = keyof typeof STORY_VARIANTS;

const rectOf = (element: HTMLElement): DOMRect => element.getBoundingClientRect();
const field = (canvasElement: HTMLElement, name: string | RegExp): HTMLElement => within(canvasElement).getByRole('textbox', { name });
const toolbar = (canvasElement: HTMLElement): HTMLElement => within(canvasElement).getByTestId('page-toolbar');
const chat = (canvasElement: HTMLElement): HTMLElement => within(canvasElement).getByRole('region', { name: 'Chat with this agent' });

/** The form comes first in the reading direction, the pane after it, and the pane ends inside the window. Returns how much wider the pane is. */
async function expectSideBySide(canvasElement: HTMLElement, form: DOMRect, pane: DOMRect): Promise<number> {
  const rtl = getComputedStyle(canvasElement).direction === 'rtl';
  await expect(rtl ? form.left - pane.right : pane.left - form.right).toBeGreaterThan(0);
  await expect(pane.height).toBeGreaterThan(window.innerHeight * 0.75);
  await expect(pane.bottom).toBeLessThan(window.innerHeight);
  return pane.width / form.width;
}

/** The element stands in the middle of the space under the shell's title row and the toolbar. */
async function expectInMiddle(element: HTMLElement, top: number): Promise<void> {
  const rect = rectOf(element);
  await expect(Math.abs(rect.top - top - (window.innerHeight - rect.bottom))).toBeLessThanOrEqual(2);
}

async function expectSaveButtons(canvasElement: HTMLElement): Promise<void> {
  const row = within(toolbar(canvasElement));
  await expect(row.getByRole('button', { name: 'Save' })).toBeEnabled();
  await expect(row.getByRole('button', { name: 'Discard' })).toBeEnabled();
}

/** What each state shows, so a story fails when its zone is lost. */
const SHOWN: Record<StateName, (canvasElement: HTMLElement) => Promise<void>> = {
  data: async (canvasElement) => {
    await expectSaveButtons(canvasElement);
    await expect(within(canvasElement).getByRole('tablist', { name: 'Agent editor sections' })).toBeInTheDocument();
    const ratio = await expectSideBySide(canvasElement, rectOf(within(canvasElement).getByTestId('form-strip')), rectOf(chat(canvasElement)));
    await expect(ratio).toBeCloseTo(1, 2);
  },
  newEntity: async (canvasElement) => {
    await expect(within(toolbar(canvasElement)).getByRole('button', { name: 'Save' })).toBeDisabled();
    await expect(within(toolbar(canvasElement)).getByRole('button', { name: 'Cancel' })).toBeEnabled();
    await expect(field(canvasElement, /^Name/)).toHaveValue('');
  },
  widePane: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('tabpanel', { name: 'Configuration' })).toContainElement(field(canvasElement, /^Toolkit Name/));
    const pane = rectOf(canvas.getByRole('region', { name: 'Tool run' }));
    await expect(await expectSideBySide(canvasElement, rectOf(field(canvasElement, /^Toolkit Name/)), pane)).toBeGreaterThan(1.75);
  },
  loading: async (canvasElement) => {
    await expect(within(toolbar(canvasElement)).getByRole('button', { name: 'Save' })).toBeDisabled();
    await expectInMiddle(within(canvasElement).getByRole('progressbar', { name: 'Loading toolkit' }), rectOf(toolbar(canvasElement)).bottom);
  },
  saveError: async (canvasElement) => {
    const notice = within(canvasElement).getByRole('alert');
    await expect(notice).toHaveTextContent('Failed to save your changes.');
    await expect(rectOf(notice).top).toBeGreaterThanOrEqual(rectOf(toolbar(canvasElement)).bottom);
    await expect(rectOf(notice).bottom).toBeLessThanOrEqual(rectOf(chat(canvasElement)).top);
  },
  notFound: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.queryByTestId('page-toolbar')).toBeNull();
    await expect(canvas.getByText('This agent no longer exists.')).toBeInTheDocument();
    const top = rectOf(canvas.getByText('Agent not found')).top - (canvas.getByRole('main').firstElementChild?.getBoundingClientRect().bottom ?? 0);
    const bottom = window.innerHeight - rectOf(canvas.getByText('This agent no longer exists.')).bottom;
    // In the middle of the page, up to the space inside the block.
    await expect(Math.abs(top - bottom)).toBeLessThan(24);
  },
  readOnly: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(field(canvasElement, /^Name/)).toBeDisabled();
    await expect(canvas.queryByRole('button', { name: 'Save' })).toBeNull();
    await expect(canvas.queryByRole('region', { name: 'Chat with this agent' })).toBeNull();
    await expect(toolbar(canvasElement)).toHaveTextContent('v2');
  },
  long: async (canvasElement) => {
    const last = within(canvasElement).getByRole('heading', { name: 'Run caps 8' });
    const before = [rectOf(toolbar(canvasElement)).top, rectOf(chat(canvasElement)).top];
    await expect(rectOf(last).top).toBeGreaterThan(window.innerHeight);
    last.scrollIntoView({ block: 'center' });
    await waitFor(() => expect(rectOf(last).bottom).toBeLessThan(window.innerHeight));
    // The form scrolled alone: the toolbar and the chat did not move.
    await expect([rectOf(toolbar(canvasElement)).top, rectOf(chat(canvasElement)).top]).toEqual(before);
  },
};

/** A narrow window: the chat stands under the form at its own height, and one scroll reaches its input. */
async function expectPaneUnderForm(canvasElement: HTMLElement): Promise<void> {
  const caps = within(canvasElement).getByRole('heading', { name: 'Run caps' });
  await expect(rectOf(chat(canvasElement)).top).toBeGreaterThan(rectOf(caps).bottom);
  await expect(rectOf(chat(canvasElement)).height).toBe(32 * Number.parseFloat(getComputedStyle(document.documentElement).fontSize));
  chat(canvasElement).scrollIntoView({ block: 'end' });
  await waitFor(() => expect(rectOf(chat(canvasElement)).bottom).toBeLessThanOrEqual(window.innerHeight));
  await expect(rectOf(caps).top).toBeLessThan(rectOf(chat(canvasElement)).top);
  await expect(rectOf(toolbar(canvasElement)).top).toBeGreaterThanOrEqual(0);
}

/** The `wide` pane needs more room: in a window where the agent's chat still stands beside its form, it stands under. */
async function expectWidePaneUnderForm(canvasElement: HTMLElement): Promise<void> {
  const pane = within(canvasElement).getByRole('region', { name: 'Tool run' });
  await expect(rectOf(pane).top).toBeGreaterThan(rectOf(field(canvasElement, /^Description/)).bottom);
}

/** The page gets its test pane later: a person's rights, or the entity, load after the form. The button stands for that moment. */
function PaneComes({ testPane, ...page }: EditorPageTemplateProps): ReactNode {
  const [hasPane, setHasPane] = useState(false);
  return (
    <EditorPageTemplate {...page} actions={<Button onClick={() => setHasPane((has) => !has)}>Test pane</Button>} testPane={hasPane && testPane} />
  );
}

/** A long form does not jump to its top when the pane comes and when it goes. */
async function expectFormKeepsPlace(canvasElement: HTMLElement): Promise<void> {
  const canvas = within(canvasElement);
  const section = canvas.getByRole('heading', { name: 'Run caps 4' });
  section.scrollIntoView({ block: 'center' });
  const inView = (): boolean => rectOf(section).top > rectOf(toolbar(canvasElement)).bottom && rectOf(section).bottom < window.innerHeight;
  await expect(inView()).toBe(true);
  await userEvent.click(canvas.getByRole('button', { name: 'Test pane' }));
  await expect(chat(canvasElement)).toBeInTheDocument();
  await expect(inView()).toBe(true);
  await userEvent.click(canvas.getByRole('button', { name: 'Test pane' }));
  await expect(canvas.queryByRole('region', { name: 'Chat with this agent' })).toBeNull();
  await expect(inView()).toBe(true);
}

const meta = {
  title: 'widgets/page-templates/EditorPageTemplate',
  component: EditorPageTemplate,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof EditorPageTemplate>;

export default meta;
type Story = StoryObj<typeof meta>;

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

export const NewEntityDark = story('newEntity', 'dark');
export const NewEntityLight = story('newEntity', 'light');
export const NewEntityForeignBrand = story('newEntity', 'foreign');
export const NewEntityRightToLeft = story('newEntity', 'rtl');
export const NewEntityCompact = story('newEntity', 'compact');

export const WidePaneDark = story('widePane', 'dark');
export const WidePaneLight = story('widePane', 'light');
export const WidePaneForeignBrand = story('widePane', 'foreign');
export const WidePaneRightToLeft = story('widePane', 'rtl');
export const WidePaneCompact = story('widePane', 'compact');

export const LoadingDark = story('loading', 'dark');
export const LoadingLight = story('loading', 'light');
export const LoadingForeignBrand = story('loading', 'foreign');
export const LoadingRightToLeft = story('loading', 'rtl');
export const LoadingCompact = story('loading', 'compact');

export const SaveErrorDark = story('saveError', 'dark');
export const SaveErrorLight = story('saveError', 'light');
export const SaveErrorForeignBrand = story('saveError', 'foreign');
export const SaveErrorRightToLeft = story('saveError', 'rtl');
export const SaveErrorCompact = story('saveError', 'compact');

export const NotFoundDark = story('notFound', 'dark');
export const NotFoundLight = story('notFound', 'light');
export const NotFoundForeignBrand = story('notFound', 'foreign');
export const NotFoundRightToLeft = story('notFound', 'rtl');
export const NotFoundCompact = story('notFound', 'compact');

export const ReadOnlyDark = story('readOnly', 'dark');
export const ReadOnlyLight = story('readOnly', 'light');
export const ReadOnlyForeignBrand = story('readOnly', 'foreign');
export const ReadOnlyRightToLeft = story('readOnly', 'rtl');
export const ReadOnlyCompact = story('readOnly', 'compact');

export const LongDark = story('long', 'dark');

const paneComes = (): Story => ({ ...story('long', 'dark', expectFormKeepsPlace), render: (args) => <PaneComes {...args} /> });

export const LongPaneComes = paneComes();

export const LongPaneComesNarrowWindow: Story = {
  ...paneComes(),
  globals: { ...STORY_VARIANTS.dark, viewport: { value: 'narrow' } },
  parameters: { viewport: { options: WINDOWS } },
};

export const DataNarrowWindow: Story = {
  ...story('data', 'dark', expectPaneUnderForm),
  globals: { ...STORY_VARIANTS.dark, viewport: { value: 'narrow' } },
  parameters: { viewport: { options: WINDOWS } },
};

export const WidePaneMediumWindow: Story = {
  ...story('widePane', 'dark', expectWidePaneUnderForm),
  globals: { ...STORY_VARIANTS.dark, viewport: { value: 'medium' } },
  parameters: { viewport: { options: WINDOWS } },
};
