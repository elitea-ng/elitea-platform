import { memo, useCallback, useEffect, useRef, useState } from 'react';
import type { RefObject } from 'react';

import AddIcon from '@mui/icons-material/Add';
import Box from '@mui/material/Box';
import ClickAwayListener from '@mui/material/ClickAwayListener';
import IconButton from '@mui/material/IconButton';
import Popper from '@mui/material/Popper';
import Tooltip from '@mui/material/Tooltip';

import { agentEditorHooks } from '@/features/agents';
import { t } from '@/shared/i18n';
import { ComposerIconButton } from '@/shared/ui/native-composer';

import { AttachmentButton } from './AttachmentButton';
import type { AttachmentButtonHandle } from './AttachmentButton';
import { AttachmentsPanel, InviteRow, MainMenuList, MenuPaper } from './PlusChatButton.parts';
import {
  createRowLabel,
  resolveActiveSubmenuView,
  visibleMenuItems,
  type PlusChatButtonEntitySubmenus,
  type PlusChatButtonSkills,
  type SubmenuKey,
} from './PlusChatButton.helpers';
import { PlusChatSubmenu } from './PlusChatSubmenu';

/**
 * Chat button primitive: PlusChatButton
 *
 * A "+" icon button that opens a dropdown menu for adding agents, pipelines,
 * toolkits, MCPs, attachments and internal-tool toggles. Every entity
 * category (agents/pipelines/toolkits/mcps) renders whatever real items the
 * composition root supplies via `entitySubmenus` and calls
 * `entitySubmenus.onSelectParticipant` on click — this widget cannot fetch
 * that data itself: the equivalent of baseline's `useApplicationSubmenu`
 * lives at `processes/chat/model/useChatEntityBrowser.ts`, a layer ABOVE
 * `widgets/` (R-L1 forbids the upward import), so wiring real data in is a
 * later composition-root stage's job, same as `participants` already was.
 * Until that lands, an omitted category just renders its own empty state
 * (`PlusChatSubmenu`'s `emptyMessage`), not fake placeholder rows.
 *
 * "Tools" renders the real internal-tools catalog
 * (`agentEditorHooks.useAvailableInternalTools()`, feature/agents — the
 * same source baseline's `PlusChatButton.jsx` reads directly) with working
 * checkboxes that call `onInternalToolsConfigChange`. "MCPs" is gated by
 * `agentEditorHooks.useIsMcpVisible()`, matching baseline's `isMcpVisible`
 * gate. "Attachments" embeds the real `AttachmentButton` (via
 * `PlusChatButton.parts.tsx`'s `AttachmentsPanel`) wired to the real
 * `onAttachFiles`/`disableAttachments`/`attachments`/`limits` props,
 * instead of discarding them.
 *
 * Split across `PlusChatButton.helpers.ts` (pure submenu-item/create-config
 * logic) and `PlusChatButton.parts.tsx` (the attachments panel + main menu
 * list JSX) purely to keep this file under the §3.5 file-length-400 and
 * cyclomatic-complexity-12 budgets.
 *
 * Prop contract (injected by the composition root through `slots.attachmentButton` / the footer row):
 *   - `onAttachFiles`                — real file-picker callback (also used by the embedded AttachmentButton)
 *   - `disableAttachments`           — disables the attachments row
 *   - `attachments`                  — current attachment list (shown + counted)
 *   - `limits`                       — optional overrides merged onto `ATTACHMENT_LIMITS` (see `AttachmentButton`'s own doc comment)
 *   - `onInternalToolsConfigChange`  — toggles a tool on/off
 *   - `internal_tools`               — currently-enabled tool names
 *   - `onCreateAgent`                — navigate/create an agent
 *   - `onCreatePipeline`             — navigate/create a pipeline
 *   - `onCreateToolkit`              — navigate/create a toolkit (`isMcp` for the MCPs category's "create new")
 *   - `participants`                 — list of participants for agent selection
 *   - `entitySubmenus`               — real pipelines/toolkits/mcps lists + the shared select callback (grouped to stay under the §3.5 12-prop budget)
 *   - `attachmentButtonRef`          — imperative drop/paste handle, attached to a hidden always-mounted
 *     `AttachmentButton` (baseline `PlusChatButton.jsx:313-320`'s `hiddenAttachment` Box). The visible
 *     attachment rows live inside a `Popper` and only exist while the menu is open, so without this
 *     hidden mount `useNewChatInputAttachmentBridge` (features/chat-input) finds `ref.current === null`
 *     and silently discards every file dropped or pasted onto the chat surface.
 */
export type { PlusChatButtonEntitySubmenus, PlusChatButtonInvite, PlusChatButtonSkills } from './PlusChatButton.helpers';

export interface PlusChatButtonProps {
  onAttachFiles?: (files: readonly File[]) => void;
  disableAttachments?: boolean;
  attachments?: readonly File[];
  limits?: Record<string, number>;
  /** Issue 3561: called with the message for a refused file, from the menu rows and from drop/paste. */
  onError?: ((message: string) => void) | undefined;
  onInternalToolsConfigChange?: (config: { key: string; value: boolean }) => void;
  internal_tools?: string[];
  onCreateAgent?: () => void;
  onCreatePipeline?: () => void;
  onCreateToolkit?: (isMcp?: boolean) => void;
  participants?: unknown[];
  entitySubmenus?: PlusChatButtonEntitySubmenus;
  attachmentButtonRef?: RefObject<AttachmentButtonHandle | null>;
  /** The desktop composer's look: the trigger is a plain `ComposerIconButton`; the menu is the same. */
  native?: boolean;
  /** The "Skills" submenu (ADR-0050 amendment 3, decision 9): a pick pins the skill to the conversation. Absent: no row. */
  skills?: PlusChatButtonSkills | undefined;
}

/**
 * The tooltip never takes the pointer: its popper sits over the button's top
 * edge, and an interactive tooltip there swallowed the click meant for the
 * button (WebKit, e2e J12). `disableInteractive` stops it keeping itself open
 * under the pointer; the popper's own `pointer-events: none` stops it catching
 * a click while it is shown.
 */
/** No bundle supplied: nothing to open and no invite row. */
const NO_SUBMENUS: PlusChatButtonEntitySubmenus = {};

const TOOLTIP_SLOT_PROPS = { popper: { style: { pointerEvents: 'none' as const } } };

interface PlusTriggerProps {
  readonly native: boolean;
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  readonly onClick: () => void;
  /** The menu is open: the tooltip stays closed, so it never covers the menu or the button. */
  readonly menuOpen: boolean;
}

/** The "+" trigger, in the web's or the desktop composer's look; the same id, name and handler either way. */
function PlusTrigger({ native, anchorRef, onClick, menuOpen }: PlusTriggerProps) {
  const [hinting, setHinting] = useState(false);
  const tooltip = t('widgets.chat.plusChatButton.tooltip', 'Add files, agents, toolkits and more...');
  if (native) {
    return (
      <ComposerIconButton ref={anchorRef} label={tooltip} data-testid="plus-menu-button" onClick={onClick}>
        <AddIcon />
      </ComposerIconButton>
    );
  }
  return (
    <Tooltip
      title={tooltip}
      placement="top"
      disableInteractive
      open={hinting && !menuOpen}
      onOpen={() => setHinting(true)}
      onClose={() => setHinting(false)}
      slotProps={TOOLTIP_SLOT_PROPS}
    >
      <IconButton
        ref={anchorRef}
        color="secondary"
        aria-label={t('widgets.chat.plusChatButton.ariaLabel', 'plus menu')}
        data-testid="plus-menu-button"
        onClick={onClick}
        sx={{ marginLeft: 0 }}
      >
        <AddIcon fontSize="small" />
      </IconButton>
    </Tooltip>
  );
}

export const PlusChatButton = memo(
  ({
    onAttachFiles = () => {},
    disableAttachments = false,
    attachments = [],
    limits = {},
    onError,
    onInternalToolsConfigChange,
    internal_tools,
    onCreateAgent,
    onCreatePipeline,
    onCreateToolkit,
    participants,
    entitySubmenus,
    attachmentButtonRef,
    native = false,
    skills,
  }: PlusChatButtonProps) => {
    const [menuOpen, setMenuOpen] = useState(false);
    const [activeSubmenu, setActiveSubmenu] = useState<SubmenuKey | null>(null);
    // #6629: the open submenu is anchored to the MAIN MENU's paper, not to
    // the hovered row. It opens beside the menu, aligned with its top edge,
    // at the same place whichever category is open. (It used to follow the
    // row, so each submenu opened at a different height.)
    const mainPaperRef = useRef<HTMLDivElement>(null);
    const [submenuAnchor, setSubmenuAnchor] = useState<HTMLElement | null>(null);
    const [searchValue, setSearchValue] = useState('');
    const anchorRef = useRef<HTMLButtonElement>(null);

    const availableTools = agentEditorHooks.useAvailableInternalTools();
    const isMcpVisible = agentEditorHooks.useIsMcpVisible();

    const { onOpen, invite } = entitySubmenus ?? NO_SUBMENUS;
    // `onOpen` is called OUTSIDE the `setMenuOpen` updater on purpose: React
    // may invoke an updater twice (StrictMode double-render), and this one
    // starts network requests.
    const toggleMenu = useCallback(() => {
      if (!menuOpen) onOpen?.();
      setMenuOpen(!menuOpen);
      if (activeSubmenu) {
        setActiveSubmenu(null);
        setSubmenuAnchor(null);
      }
    }, [menuOpen, activeSubmenu, onOpen]);

    const closeSubmenu = useCallback(() => {
      setActiveSubmenu(null);
      setSubmenuAnchor(null);
      setSearchValue('');
    }, []);

    const closeMenu = useCallback(() => {
      setMenuOpen(false);
      setActiveSubmenu(null);
      setSubmenuAnchor(null);
      setSearchValue('');
    }, []);

    useEffect(() => {
      if (!menuOpen) return undefined;
      const handleEscape = (event: globalThis.KeyboardEvent) => {
        if (event.key !== 'Escape') return;
        event.preventDefault();
        event.stopPropagation();
        if (activeSubmenu !== null) {
          closeSubmenu();
          return;
        }
        closeMenu();
        anchorRef.current?.focus();
      };
      window.addEventListener('keydown', handleEscape, true);
      return () => window.removeEventListener('keydown', handleEscape, true);
    }, [menuOpen, activeSubmenu, closeSubmenu, closeMenu]);

    // The hovered row is not the anchor any more; the main menu paper is,
    // and it is mounted whenever a row can be hovered.
    const handleSubmenuOpen = useCallback((key: SubmenuKey) => {
      setActiveSubmenu(key);
      setSubmenuAnchor(mainPaperRef.current);
      // Each category has its own search; carrying the previous one over
      // would silently filter the newly-opened list by an unrelated string.
      setSearchValue('');
    }, []);

    const handleCreateAgent = useCallback(() => {
      onCreateAgent?.();
      closeMenu();
    }, [onCreateAgent, closeMenu]);

    const handleCreatePipeline = useCallback(() => {
      onCreatePipeline?.();
      closeMenu();
    }, [onCreatePipeline, closeMenu]);

    const handleCreateToolkit = useCallback(() => {
      onCreateToolkit?.();
      closeMenu();
    }, [onCreateToolkit, closeMenu]);

    const handleCreateMcp = useCallback(() => {
      onCreateToolkit?.(true);
      closeMenu();
    }, [onCreateToolkit, closeMenu]);

    const handleCreateSkill = useCallback(() => {
      skills?.onCreate?.();
      closeMenu();
    }, [skills, closeMenu]);

    const handleSelectParticipant = useCallback(
      (participant: unknown) => {
        entitySubmenus?.onSelectParticipant?.(participant);
        closeMenu();
      },
      [entitySubmenus, closeMenu],
    );

    const handleToggleParticipant = useCallback(
      (participant: unknown) => {
        entitySubmenus?.onSelectParticipant?.(participant);
      },
      [entitySubmenus],
    );

    const { items: submenuItems, createConfig } = resolveActiveSubmenuView(activeSubmenu, {
      participants,
      entities: entitySubmenus,
      availableTools,
      enabledToolNames: internal_tools,
      onInternalToolsConfigChange,
      onSelect: handleSelectParticipant,
      onToggle: handleToggleParticipant,
      onCreate: {
        agents: handleCreateAgent,
        pipelines: handleCreatePipeline,
        toolkits: handleCreateToolkit,
        mcps: handleCreateMcp,
        skills: handleCreateSkill,
      },
      skills,
    });

    return (
      <>
        {/*
          * The drag-and-drop / paste target. The visible AttachmentButton rows
          * below are inside a Popper and unmount whenever the menu is closed,
          * so the injected imperative handle must live on this always-mounted
          * instance instead (baseline PlusChatButton.jsx:313-320's
          * `hiddenAttachment` Box). `dropTargetOnly` renders no DOM for it at
          * all — see that prop's own doc for why a hidden CONTROL was worse
          * than none.
          */}
        <AttachmentButton
          dropTargetOnly
          ref={attachmentButtonRef}
          onAttachFiles={onAttachFiles}
          disableAttachments={disableAttachments}
          attachments={attachments}
          limits={limits}
          onError={onError}
        />

        <PlusTrigger native={native} anchorRef={anchorRef} onClick={toggleMenu} menuOpen={menuOpen} />

        <Popper
          open={menuOpen}
          anchorEl={anchorRef.current}
          placement="bottom-start"
          sx={{ zIndex: 9998 }}
        >
          {/*
            * ONE ClickAwayListener around BOTH papers. The submenu renders in
            * its own portal, so a listener that only wrapped the main paper
            * would treat every click inside the submenu — selecting an agent,
            * ticking a module — as a click away and close the menu underneath
            * the pointer.
            */}
          <ClickAwayListener onClickAway={closeMenu}>
            <Box>
              <Box ref={mainPaperRef}>
              <MenuPaper>
                <MainMenuList
                  items={visibleMenuItems(isMcpVisible, skills)}
                  onSelectSubmenu={handleSubmenuOpen}
                  inviteRow={<InviteRow invite={invite} onHover={closeSubmenu} onPicked={closeMenu} />}
                  attachRow={
                    <Box onMouseEnter={closeSubmenu}>
                      <AttachmentButton
                        showLabel
                        disableAttachments={disableAttachments}
                        attachments={attachments}
                        onAttachFiles={onAttachFiles}
                        limits={limits}
                        onError={onError}
                      />
                    </Box>
                  }
                />
              </MenuPaper>
              </Box>

              <Popper
                open={activeSubmenu !== null && submenuAnchor !== null}
                anchorEl={submenuAnchor}
                placement="right-start"
                modifiers={[{ name: 'offset', options: { offset: [0, 4] } }]}
                sx={{ zIndex: 9999 }}
              >
                <MenuPaper fixedWidth>
                  {activeSubmenu === 'attachments' ? (
                    <AttachmentsPanel
                      disableAttachments={disableAttachments}
                      attachments={attachments}
                      onAttachFiles={onAttachFiles}
                      limits={limits}
                      onError={onError}
                    />
                  ) : (
                    <PlusChatSubmenu
                      items={submenuItems}
                      searchValue={searchValue}
                      onSearchChange={(e) => setSearchValue(e.target.value)}
                      searchPlaceholder={t('widgets.chat.plusChatButton.searchPlaceholder', 'Search...')}
                      showCreateNew={createConfig?.showCreateNew ?? false}
                      onCreateNew={createConfig?.onCreateNew}
                      createNewLabel={createRowLabel(createConfig)}
                      emptyMessage={t('widgets.chat.plusChatButton.noItemsAvailable', 'Nothing available')}
                      noResultsMessage={t('widgets.chat.plusChatButton.noItemsFound', 'No items found')}
                      isLoading={false}
                    />
                  )}
                </MenuPaper>
              </Popper>
            </Box>
          </ClickAwayListener>
        </Popper>
      </>
    );
  },
);

PlusChatButton.displayName = 'PlusChatButton';
