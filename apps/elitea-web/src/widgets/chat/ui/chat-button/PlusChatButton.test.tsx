/**
 * Pins the drop/paste attachment handle on the "+" menu.
 *
 * `useNewChatInputAttachmentBridge` (features/chat-input) delivers dropped
 * and pasted files exclusively through `attachmentButtonRef.current.onDrop`
 * and silently no-ops while `current` is null. On the chat surface the "+"
 * menu is the composer's left-hand control, and its visible attachment rows
 * live inside a Popper that only mounts while the menu is open — so the
 * handle must attach to the hidden, always-mounted `AttachmentButton`
 * (baseline `PlusChatButton.jsx:313-320`). Before that hidden mount existed,
 * `ref.current` stayed null forever and every file dropped or pasted onto
 * /chat was discarded without any error — which is exactly what these
 * assertions fail on.
 *
 * Harness: `PlusChatButton` reads `agentEditorHooks.useAvailableInternalTools`
 * (router context via `useSelectedProjectId`) and `useIsMcpVisible` (the real
 * `GET /elitea_core/platform_settings/prompt_lib` query), so the mount gets a
 * memory router + QueryClient and the settings endpoint is substituted at the
 * network boundary (MSW, per R-M1) — same ingredients as
 * `features/chat-input/ui/NewChatInput.test.tsx`'s own harness, minus the
 * socket (nothing here mounts the voice loop).
 */
import { createRef } from 'react';
import type { ReactElement, RefObject } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { remToPx } from '@/shared/ui/lib/testTheme';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { ATTACHMENT_LIMITS } from '@/shared/lib/attachments';
import { server } from '@/test/setup';

import { PlusChatButton } from './PlusChatButton';
import type { PlusChatButtonEntitySubmenus, PlusChatButtonSkills } from './PlusChatButton';
import type { AttachmentButtonHandle } from './AttachmentButton';

const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

afterEach(() => {
  resetGeneratedClient();
});

async function renderPlusButton(props: {
  readonly attachmentButtonRef: RefObject<AttachmentButtonHandle | null>;
  readonly onAttachFiles: (files: readonly File[]) => void;
  readonly skills?: PlusChatButtonSkills;
  readonly entitySubmenus?: PlusChatButtonEntitySubmenus;
  readonly onError?: (message: string) => void;
}): Promise<{ readonly container: HTMLElement; readonly navigate: (to: string) => Promise<void> }> {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/platform_settings/prompt_lib`, () => HttpResponse.json({ mcp_enabled: true, mcp_in_menu_enabled: true })),
  );

  function RootComponent(): ReactElement {
    return (
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <PlusChatButton attachmentButtonRef={props.attachmentButtonRef} onAttachFiles={props.onAttachFiles} onError={props.onError} {...(props.skills ? { skills: props.skills } : {})} {...(props.entitySubmenus ? { entitySubmenus: props.entitySubmenus } : {})} />
          {/* The composer's message input, beside the "+" as on the chat page. */}
          <textarea aria-label="Message" />
        </ThemeProvider>
      </QueryClientProvider>
    );
  }
  const router = createRouter({
    routeTree: createRootRoute({ component: RootComponent }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    // Toolkit-schema queries stay disabled on an undefined project id
    // (`useToolkitTypeSchemas`'s own `enabled` gate), so no handler is needed.
    context: { auth: { getSelectedProjectId: () => undefined } },
  });
  const view = render(<RouterProvider router={router} />);
  await waitFor(() => {
    expect(screen.getByTestId('plus-menu-button')).toBeInTheDocument();
  });
  return { container: view.container, navigate: (to: string) => router.navigate({ to }) };
}

describe('PlusChatButton — drop/paste attachment handle', () => {
  it('exposes the imperative onDrop handle while the menu is CLOSED', async () => {
    const ref = createRef<AttachmentButtonHandle | null>();
    await renderPlusButton({ attachmentButtonRef: ref, onAttachFiles: vi.fn() });

    // The menu has never been opened — the Popper rows don't exist. The
    // handle must be live anyway, or every drop/paste is a silent no-op.
    expect(ref.current).not.toBeNull();
  });

  it('dispatches dropped files through the handle to onAttachFiles', async () => {
    const ref = createRef<AttachmentButtonHandle | null>();
    const onAttachFiles = vi.fn<(files: readonly File[]) => void>();
    await renderPlusButton({ attachmentButtonRef: ref, onAttachFiles });

    const file = new File(['hello'], 'notes.txt', { type: 'text/plain' });
    act(() => {
      ref.current?.onDrop({ dataTransfer: { files: [file] }, preventDefault: () => {} });
    });

    expect(onAttachFiles).toHaveBeenCalledTimes(1);
    expect(onAttachFiles.mock.calls[0]?.[0]).toEqual([file]);
  });

  /**
   * The same always-mounted instance, seen from the page.
   *
   * It used to render the normal icon button inside a 0x0,
   * `pointer-events: none` Box. That put a permanently dead "attach files"
   * button in the accessibility tree, and with the menu closed it was the ONLY
   * match for that name — so a screen reader, a test or an agent driving the
   * browser found the dead control first, clicked it, got nothing, and
   * concluded attachments were broken. Hiding it with `aria-hidden` merely
   * traded that for an axe `aria-hidden-focus` violation, because it stayed
   * focusable. `dropTargetOnly` renders no DOM for it at all.
   */
  it('gives the always-mounted drop target no DOM of its own', async () => {
    const ref = createRef<AttachmentButtonHandle | null>();
    const { container } = await renderPlusButton({ attachmentButtonRef: ref, onAttachFiles: vi.fn() });

    expect(screen.queryByRole('button', { name: 'attach files' })).toBeNull();
    expect(container.querySelector('input[type="file"]')).toBeNull();
    // …and the handle it exists for is live anyway.
    expect(ref.current).not.toBeNull();
  });
});

/**
 * #6629: every submenu opens beside the main menu, aligned with its top edge,
 * and has one width — whichever category row opened it. jsdom has no layout,
 * so the rows and the menu paper get fake boxes at different heights: a
 * submenu anchored to the hovered ROW would move between the two categories.
 */
describe('PlusChatButton — submenu position and size (#6629)', () => {
  const realRect = Object.getOwnPropertyDescriptor(Element.prototype, 'getBoundingClientRect');
  const TOPS: Record<string, number> = { 'plus-menu-tools': 90, 'plus-menu-agents': 134, 'plus-menu-pipelines': 178 };

  afterEach(() => {
    if (realRect) Object.defineProperty(Element.prototype, 'getBoundingClientRect', realRect);
  });

  function fakeLayout(): void {
    Element.prototype.getBoundingClientRect = function fakeRect(this: Element): DOMRect {
      const owner = this.closest('[data-testid]');
      const top = TOPS[owner?.getAttribute('data-testid') ?? ''] ?? 0;
      return DOMRect.fromRect({ x: 20, y: top, width: 280, height: 40 });
    };
  }

  function submenuPopper(): HTMLElement {
    // MUI's Popper root carries role="tooltip".
    const popper = screen.getByTestId('plus-submenu-paper').closest<HTMLElement>('[role="tooltip"]');
    if (!popper) throw new Error('the submenu is not in a Popper');
    return popper;
  }

  it('opens every category at the same place, at one fixed width', async () => {
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn() });
    fakeLayout();
    act(() => {
      screen.getByTestId('plus-menu-button').click();
    });
    await waitFor(() => expect(screen.getByTestId('plus-menu-agents')).toBeInTheDocument());

    act(() => {
      screen.getByTestId('plus-menu-agents').dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    });
    await waitFor(() => expect(submenuPopper().style.transform).not.toBe(''));
    const agentsTransform = submenuPopper().style.transform;
    expect(screen.getByTestId('plus-submenu-paper')).toHaveStyle({ width: remToPx('17.5rem') });

    act(() => {
      screen.getByTestId('plus-menu-pipelines').dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    });
    await waitFor(() => expect(submenuPopper().style.transform).not.toBe(''));
    expect(submenuPopper().style.transform).toBe(agentsTransform);
    // Not a row top (134 or 178): the submenu follows the menu, not the row.
    expect(agentsTransform).not.toMatch(/134px|178px/);
  });
});

/**
 * ADR-0050 amendment 3, decision 9: + -> Skills is a submenu like its
 * neighbours, with a search, Create Skill and the project skills. A switch
 * pins or unpins the skill; the menu stays open, as it does for a toolkit.
 */
describe('PlusChatButton — Skills submenu (ADR-0050 amendment 3)', () => {
  function skillsBundle(overrides: Partial<PlusChatButtonSkills> = {}): PlusChatButtonSkills {
    return {
      items: [
        { id: '7', name: 'DeployCheck', pinned: false },
        { id: '8', name: 'Release notes', pinned: true },
      ],
      onToggle: vi.fn(),
      onCreate: vi.fn(),
      ...overrides,
    };
  }

  async function openSkills(skills: PlusChatButtonSkills): Promise<void> {
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn(), skills });
    act(() => {
      screen.getByTestId('plus-menu-button').click();
    });
    await waitFor(() => expect(screen.getByTestId('plus-menu-skills')).toBeInTheDocument());
    act(() => {
      screen.getByTestId('plus-menu-skills').click();
    });
    await waitFor(() => expect(screen.getByTestId('plus-submenu-paper')).toBeInTheDocument());
  }

  function skillRow(id: string): HTMLElement {
    const row = document.querySelector<HTMLElement>(`[data-item-key="skill-${id}"]`);
    if (row === null) throw new Error(`no row for skill ${id}`);
    return row;
  }

  it('opens a submenu with search, Create Skill and the skills, each switched on when it is pinned', async () => {
    await openSkills(skillsBundle());

    expect(screen.getByRole('textbox', { name: 'Search...' })).toBeInTheDocument();
    expect(screen.getByTestId('plus-submenu-create-new')).toHaveTextContent('Create Skill');
    expect(skillRow('7')).toHaveTextContent('DeployCheck');
    expect(skillRow('7').querySelector('input[type="checkbox"]')).not.toBeChecked();
    expect(skillRow('8').querySelector('input[type="checkbox"]')).toBeChecked();
  });

  it('shows a skill’s argument hint under its name (issue 3895)', async () => {
    await openSkills(skillsBundle({ items: [{ id: '7', name: 'DeployCheck', pinned: false, argumentHint: '[environment]' }, { id: '8', name: 'Release notes', pinned: true }] }));

    expect(skillRow('7')).toHaveTextContent('DeployCheck[environment]');
    expect(skillRow('8')).toHaveTextContent(/^Release notes$/);
  });

  it('pins a skill with one click and keeps the menu open', async () => {
    const skills = skillsBundle();
    await openSkills(skills);

    act(() => {
      skillRow('7').click();
    });

    expect(skills.onToggle).toHaveBeenCalledTimes(1);
    expect(skills.onToggle).toHaveBeenCalledWith(expect.objectContaining({ id: '7', pinned: false }));
    expect(screen.getByTestId('plus-submenu-paper')).toBeInTheDocument();
  });

  it('filters the skills by the search', async () => {
    await openSkills(skillsBundle());

    fireEvent.change(screen.getByRole('textbox', { name: 'Search...' }), { target: { value: 'deploy' } });

    expect(skillRow('7')).toBeInTheDocument();
    expect(document.querySelector('[data-item-key="skill-8"]')).toBeNull();
  });

  it('Create Skill calls onCreate and closes the menu', async () => {
    const skills = skillsBundle();
    await openSkills(skills);

    act(() => {
      screen.getByTestId('plus-submenu-create-new').click();
    });

    expect(skills.onCreate).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(screen.queryByTestId('plus-menu-skills')).toBeNull());
  });

  it('has no create row without onCreate, and no Skills row without skills', async () => {
    const { onCreate: _omitted, ...withoutCreate } = skillsBundle();
    await openSkills(withoutCreate);
    expect(screen.queryByTestId('plus-submenu-create-new')).toBeNull();
  });

  it('shows no Skills row when the composer offers no skills', async () => {
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn() });
    act(() => {
      screen.getByTestId('plus-menu-button').click();
    });
    await waitFor(() => expect(screen.getByTestId('plus-menu-agents')).toBeInTheDocument());
    expect(screen.queryByTestId('plus-menu-skills')).toBeNull();
  });

  it('closes the Skills submenu on Escape before the main menu', async () => {
    await openSkills(skillsBundle());

    act(() => {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    });
    await waitFor(() => expect(screen.queryByTestId('plus-submenu-paper')).toBeNull());
    expect(screen.getByTestId('plus-menu-skills')).toBeInTheDocument();

    act(() => {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    });
    await waitFor(() => expect(screen.queryByTestId('plus-menu-skills')).toBeNull());
  });
});

/**
 * e2e J12 (WebKit): the "+" button's own tooltip sat over the button and took
 * the click meant for it. The tooltip must never take the pointer, and must
 * not stay open while the menu is open.
 */
describe('PlusChatButton — the tooltip never covers the button', () => {
  const TOOLTIP = 'Add files, agents, toolkits and more...';

  async function showTooltip(): Promise<HTMLElement> {
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn() });
    fireEvent.mouseOver(screen.getByTestId('plus-menu-button'));
    const tooltip = await screen.findByRole('tooltip', { name: TOOLTIP });
    return tooltip;
  }

  it('closes when the page changes under a still pointer (issue 3911)', async () => {
    const view = await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn() });
    fireEvent.mouseOver(screen.getByTestId('plus-menu-button'));
    await screen.findByRole('tooltip', { name: TOOLTIP });

    // No pointer-leave: the composer stays mounted while the route changes.
    await act(async () => {
      await view.navigate('/agents');
    });

    await waitFor(() => expect(screen.queryByRole('tooltip', { name: TOOLTIP })).toBeNull());
    expect(screen.getByTestId('plus-menu-button')).toBeInTheDocument();
  });

  it('takes no pointer events while it is open', async () => {
    const tooltip = await showTooltip();
    expect(tooltip).toHaveStyle({ pointerEvents: 'none' });
  });

  it('lets the button be clicked with the tooltip open, and closes the tooltip while the menu is open', async () => {
    await showTooltip();

    act(() => {
      screen.getByTestId('plus-menu-button').click();
    });

    await waitFor(() => expect(screen.getByTestId('plus-menu-agents')).toBeInTheDocument());
    await waitFor(() => expect(screen.queryByRole('tooltip', { name: TOOLTIP })).toBeNull());

    // Hovering the button again while the menu is open does not bring it back.
    fireEvent.mouseOver(screen.getByTestId('plus-menu-button'));
    await new Promise((resolve) => setTimeout(resolve, 150));
    expect(screen.queryByRole('tooltip', { name: TOOLTIP })).toBeNull();
  });
});

/**
 * Issue 4093: the tooltip stayed up over the message input after the pointer and focus had left. While the menu is
 * open the tooltip is held shut and MUI reports no close for it, so the open flag outlived the menu and the tooltip
 * reappeared, unowned, when the menu closed.
 */
describe('PlusChatButton — the tooltip does not outlive the pointer or the focus (issue 4093)', () => {
  const TOOLTIP = 'Add files, agents, toolkits and more...';
  const noTooltip = () => expect(screen.queryByRole('tooltip', { name: TOOLTIP })).toBeNull();
  /** Longer than MUI's enter delay, so a tooltip that was going to open has opened. */
  const settle = () =>
    act(() => {
      vi.advanceTimersByTime(250);
    });
  // Fake clock (still advancing for `waitFor`): the enter delay is passed by advancing it, not by waiting on it.
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
  });
  /**
   * jsdom never matches `:focus-visible`. A browser does after a key press (Tab, or the Escape that closes the menu),
   * so these tests make the "+" button match it while it has focus, as the browser would for a keyboard user.
   */
  function keyboardModality(): void {
    const button = screen.getByTestId('plus-menu-button');
    vi.spyOn(button, 'matches').mockImplementation((selector: string) =>
      selector === ':focus-visible' ? button === document.activeElement : HTMLElement.prototype.matches.call(button, selector),
    );
  }
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  async function openMenuFromHover(): Promise<HTMLElement> {
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn() });
    const button = screen.getByTestId('plus-menu-button');
    fireEvent.mouseOver(button);
    await screen.findByRole('tooltip', { name: TOOLTIP });
    act(() => {
      button.focus();
      button.click();
    });
    await waitFor(() => expect(screen.getByTestId('plus-menu-agents')).toBeInTheDocument());
    // The pointer leaves the button for the menu while the tooltip is held shut.
    // The pointer is well clear of the button before the user does anything else.
    fireEvent.mouseLeave(button);
    settle();
    return button;
  }

  it('stays closed when the menu is closed by a click into the message input', async () => {
    await openMenuFromHover();
    const input = screen.getByRole('textbox', { name: 'Message' });
    // Press: focus leaves the button while the menu is still open. Release, a moment later: the click closes it.
    act(() => {
      fireEvent.mouseDown(input);
      input.focus();
    });
    settle();
    act(() => {
      fireEvent.mouseUp(input);
      fireEvent.click(input);
    });
    await waitFor(() => expect(screen.queryByTestId('plus-menu-agents')).toBeNull());
    fireEvent.change(input, { target: { value: '#case' } });

    settle();
    noTooltip();
  });

  it('stays closed when Escape closes the menu and hands focus back to the button', async () => {
    const button = await openMenuFromHover();
    keyboardModality();
    act(() => {
      button.blur();
    });
    act(() => {
      fireEvent.keyDown(window, { key: 'Escape' });
    });
    await waitFor(() => expect(screen.queryByTestId('plus-menu-agents')).toBeNull());
    expect(button).toHaveFocus();

    settle();
    noTooltip();

    // The user tabs away and back: that focus is theirs, and the tooltip shows for it.
    act(() => {
      screen.getByRole('textbox', { name: 'Message' }).focus();
    });
    act(() => {
      button.focus();
    });
    await screen.findByRole('tooltip', { name: TOOLTIP });
  });

  it('closes when focus moves from the button to the message input', async () => {
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn() });
    const button = screen.getByTestId('plus-menu-button');
    act(() => {
      button.focus();
    });
    fireEvent.mouseOver(button);
    await screen.findByRole('tooltip', { name: TOOLTIP });

    // Focus alone: the pointer has not left the button.
    act(() => {
      screen.getByRole('textbox', { name: 'Message' }).focus();
    });

    await waitFor(noTooltip);
  });

  it('still opens for a keyboard user who tabs onto the button', async () => {
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn() });
    keyboardModality();
    act(() => {
      screen.getByTestId('plus-menu-button').focus();
    });
    await screen.findByRole('tooltip', { name: TOOLTIP });

    act(() => {
      screen.getByRole('textbox', { name: 'Message' }).focus();
    });
    await waitFor(noTooltip);
  });
});

/** Issue 3561: a refused file must say why, from the menu row and from drop/paste alike. */
describe('PlusChatButton — refused attachments', () => {
  function oversizedImage(): File {
    const file = new File(['x'], 'qa5-big.png', { type: 'image/png' });
    Object.defineProperty(file, 'size', { value: ATTACHMENT_LIMITS.MAX_IMAGE_FILE_SIZE + 1 });
    return file;
  }

  it('reports a dropped file that is too large, naming the file and the limit', async () => {
    const ref = createRef<AttachmentButtonHandle | null>();
    const onAttachFiles = vi.fn<(files: readonly File[]) => void>();
    const onError = vi.fn<(message: string) => void>();
    await renderPlusButton({ attachmentButtonRef: ref, onAttachFiles, onError });

    act(() => {
      ref.current?.onDrop({ dataTransfer: { files: [oversizedImage()] }, preventDefault: () => {} });
    });

    expect(onAttachFiles).not.toHaveBeenCalled();
    expect(onError).toHaveBeenCalledTimes(1);
    expect(onError.mock.calls[0]?.[0]).toContain('qa5-big.png');
    expect(onError.mock.calls[0]?.[0]).toContain('5.0MB');
  });

  it('reports a file picked from the Attach Files row', async () => {
    const onAttachFiles = vi.fn<(files: readonly File[]) => void>();
    const onError = vi.fn<(message: string) => void>();
    await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles, onError });
    act(() => {
      screen.getByTestId('plus-menu-button').click();
    });
    await waitFor(() => expect(screen.getByTestId('plus-menu-attachments')).toBeInTheDocument());

    const input = document.querySelector<HTMLInputElement>('input[type="file"]');
    if (input === null) throw new Error('Expected the Attach Files row to own a file input');
    Object.defineProperty(input, 'files', { configurable: true, value: [oversizedImage()] });
    fireEvent.change(input);

    expect(onAttachFiles).not.toHaveBeenCalled();
    expect(onError).toHaveBeenCalledTimes(1);
    expect(onError.mock.calls[0]?.[0]).toContain('qa5-big.png');
  });

  /** Issue 3708: a new chat in a team project offers "Invite Users" in the "+" menu; any other surface has no row. */
  describe('Invite Users', () => {
    async function openMenu(entitySubmenus?: PlusChatButtonEntitySubmenus): Promise<void> {
      await renderPlusButton({ attachmentButtonRef: createRef<AttachmentButtonHandle | null>(), onAttachFiles: vi.fn(), ...(entitySubmenus ? { entitySubmenus } : {}) });
      act(() => {
        screen.getByTestId('plus-menu-button').click();
      });
      await waitFor(() => expect(screen.getByTestId('plus-menu-attachments')).toBeInTheDocument());
    }

    it('has no row unless the composer offers one', async () => {
      await openMenu();
      expect(screen.queryByTestId('plus-menu-invite')).not.toBeInTheDocument();
    });

    it('opens the picker from the row and closes the menu', async () => {
      const onOpen = vi.fn();
      await openMenu({ invite: { count: 0, onOpen } });
      act(() => {
        screen.getByTestId('plus-menu-invite').click();
      });
      expect(onOpen).toHaveBeenCalledTimes(1);
      await waitFor(() => expect(screen.queryByTestId('plus-menu-invite')).not.toBeInTheDocument());
    });

    it('says how many people are waiting to join', async () => {
      await openMenu({ invite: { count: 2, onOpen: vi.fn() } });
      expect(screen.getByTestId('plus-menu-invite')).toHaveTextContent('Invite Users (2)');
    });
  });
});

/**
 * #4031: the lists hold one page, so the typed search must reach the
 * composition root, which sends it to the server. Before, the text stayed in
 * this widget and filtered only the loaded page.
 */
describe('PlusChatButton — search reaches the composition root (#4031)', () => {
  it('reports the open submenu and its search text, and the reset when the submenu closes', async () => {
    const onSearch = vi.fn();
    await renderPlusButton({
      attachmentButtonRef: createRef<AttachmentButtonHandle | null>(),
      onAttachFiles: vi.fn(),
      entitySubmenus: { toolkits: [{ id: '1', name: 'Newest' }], onSearch },
    });
    act(() => {
      screen.getByTestId('plus-menu-button').click();
    });
    await waitFor(() => expect(screen.getByTestId('plus-menu-toolkits')).toBeInTheDocument());
    act(() => {
      screen.getByTestId('plus-menu-toolkits').click();
    });
    await waitFor(() => expect(screen.getByRole('textbox', { name: 'Search...' })).toBeInTheDocument());
    expect(onSearch).toHaveBeenLastCalledWith('toolkits', '');

    fireEvent.change(screen.getByRole('textbox', { name: 'Search...' }), { target: { value: 'qa5-files-12101450' } });
    expect(onSearch).toHaveBeenLastCalledWith('toolkits', 'qa5-files-12101450');

    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(onSearch).toHaveBeenLastCalledWith('', ''));
  });
});
