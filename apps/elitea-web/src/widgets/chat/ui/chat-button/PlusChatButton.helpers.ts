/**
 * Pure (non-JSX) helpers for `PlusChatButton.tsx` — split out purely to
 * keep that file under the §3.5 file-length-400 budget, same rationale as
 * `AgentEditorPanel.derive.ts`/`NewChatInput.types.ts` elsewhere in this
 * codebase.
 */
import { t } from '@/shared/i18n';
import { ApplicationsIcon } from '@/shared/ui/icons/applications-icon';
import { FlowIcon } from '@/shared/ui/icons/flow-icon';
import { McpIcon } from '@/shared/ui/icons/mcp-icon';
import { SkillIcon } from '@/shared/ui/icons/skill-icon';
import type { SvgIconComponent } from '@/shared/ui/icons/svg-icon.types';
import { ToolIcon } from '@/shared/ui/icons/tool-icon';
import { ValueIcon } from '@/shared/ui/icons/value-icon';

export interface PlusChatButtonEntitySubmenus {
  readonly agents?: readonly unknown[];
  readonly pipelines?: readonly unknown[];
  readonly toolkits?: readonly unknown[];
  readonly mcps?: readonly unknown[];
  readonly onSelectParticipant?: (participant: unknown) => void;
  readonly getParticipantMenuState?: (participant: unknown) => {
    readonly checked?: boolean;
    readonly pending?: boolean;
  };
  /**
   * Fired the first time the menu is opened, so the composition root can
   * defer its four participant queries until someone actually looks. Carried
   * in this bundle rather than as its own `PlusChatButton` prop because the
   * bundle is already threaded through every layer between `processes/chat`
   * and this widget, and the two travel together by definition.
   */
  readonly onOpen?: () => void;
  /**
   * The open submenu's search text, reported as it changes (`''` submenu when
   * none is open), so the composition root can send it to the server: the
   * lists hold one page, and a search over that page alone misses an older
   * entity (#4031). The items handed back are still narrowed here at once.
   */
  readonly onSearch?: (submenu: string, query: string) => void;
  /**
   * "Invite Users" (issue 3708): a direct action row at the foot of the menu, offered only to a new chat in a team
   * project, before its first message. Absent: no row.
   */
  readonly invite?: PlusChatButtonInvite | undefined;
}

/** The "Invite Users" row: `count` people are already waiting to join the chat, `onOpen` opens the picker. */
export interface PlusChatButtonInvite {
  readonly count: number;
  readonly onOpen: () => void;
}

/** One project skill in the "+" menu's Skills submenu (ADR-0050 amendment 3, decision 9). */
interface PlusChatSkillItem {
  readonly id: string;
  readonly name: string;
  /** Pinned to this conversation: the row's switch is on. */
  readonly pinned: boolean;
  /** A pin or an unpin of this skill is in flight. */
  readonly pending?: boolean;
  /** The skill's `argument-hint` (client contract 1.134), shown under its name. */
  readonly argumentHint?: string;
}

/**
 * The Skills submenu (ADR-0050 amendment 3, decision 9): the project's skills,
 * each switched on when it is pinned to the conversation. A switch pins or
 * unpins; the `~` and `/skill` picks in the message box stay the one-message
 * pick. Absent: no Skills row.
 */
export interface PlusChatButtonSkills {
  readonly items: readonly PlusChatSkillItem[];
  readonly onToggle: (item: PlusChatSkillItem) => void;
  /** "Create Skill"; absent: no create row. */
  readonly onCreate?: (() => void) | undefined;
}

/**
 * `attachments` is NOT a submenu key any more — see `MENU_ITEMS`. It stays in
 * the union because `resolveActiveSubmenuView`'s exhaustive switch and the
 * component's `activeSubmenu` state are both still typed by it, and a caller
 * may still open the attachments panel directly.
 */
export type SubmenuKey = 'agents' | 'pipelines' | 'toolkits' | 'mcps' | 'skills' | 'attachments' | 'tools';

export interface MenuItemDef {
  key: string;
  label: string;
  /** The ported icon component rendered at the start of the row. */
  Icon: SvgIconComponent;
  submenu?: SubmenuKey;
}

/**
 * The expandable rows, in the baseline's own order and wording
 * (`PlusChatButton.jsx:42-48`'s `EXPANDABLE_ITEMS`).
 *
 * Three corrections against what this file used to state:
 *
 *  - **"Modules", not "Tools".** The internal-tools toggles (Image creation,
 *    Data Analysis, Planner, Python Sandbox, Swarm Mode, …) are labelled
 *    `Modules` in the product. "Tools" reads as the toolkits below it.
 *  - **Modules comes FIRST**, before the four entity categories.
 *  - **Attachments is not in this list.** The baseline renders the
 *    attachment control as its own row above these — a direct action with a
 *    remaining-file count, not a category that opens a submenu. Burying it
 *    one level down made attaching a file a two-click operation that the
 *    reference does in one.
 *
 * `icon` was an emoji string. Emoji render in the OS's own colour and metrics
 * and sit outside the icon set entirely; these are the ported assets the rest
 * of the app uses.
 */
const MENU_ITEMS: MenuItemDef[] = [
  { key: 'tools', label: t('widgets.chat.plusChatButton.menuModules', 'Modules'), Icon: ValueIcon, submenu: 'tools' },
  { key: 'agents', label: t('widgets.chat.plusChatButton.menuAgents', 'Agents'), Icon: ApplicationsIcon, submenu: 'agents' },
  { key: 'pipelines', label: t('widgets.chat.plusChatButton.menuPipelines', 'Pipelines'), Icon: FlowIcon, submenu: 'pipelines' },
  { key: 'toolkits', label: t('widgets.chat.plusChatButton.menuToolkits', 'Toolkits'), Icon: ToolIcon, submenu: 'toolkits' },
  { key: 'mcps', label: t('widgets.chat.plusChatButton.menuMcps', 'MCPs'), Icon: McpIcon, submenu: 'mcps' },
];

/** The Skills row: a submenu like its neighbours (ADR-0050 amendment 3, decision 9), shown last, when the composer offers skills. */
const SKILLS_MENU_ITEM: MenuItemDef = { key: 'skills', label: t('widgets.chat.plusChatButton.menuSkills', 'Skills'), Icon: SkillIcon, submenu: 'skills' };

/** The rows of the main menu: MCPs only when the deployment shows them, Skills only when the composer offers them. */
export function visibleMenuItems(isMcpVisible: boolean, skills: PlusChatButtonSkills | undefined): MenuItemDef[] {
  const items = MENU_ITEMS.filter((item) => item.key !== 'mcps' || isMcpVisible);
  return skills === undefined ? items : [...items, SKILLS_MENU_ITEM];
}

interface SubmenuItem {
  key: string;
  label: string;
  onClick?: () => void;
  checked?: boolean;
  pending?: boolean;
  /** A tool this deployment cannot run (issue 3362): shown off and disabled, with `reason`. */
  disabled?: boolean;
  reason?: string;
  /** Quiet text under the label (a skill's argument hint); `reason` wins when both are set. */
  secondary?: string;
}

/** A Modules row: `available`/`unavailableReason` are `useAvailableInternalTools`' answer from `/runtime_capabilities`. */
interface ToolOption {
  readonly name: string;
  readonly title: string;
  readonly available?: boolean;
  readonly unavailableReason?: string;
}

/**
 * The Modules rows. A tool the deployment cannot run (no image model, no code sandbox, not on this worker) is shown
 * off and disabled with the reason, and has no click: it cannot be switched on from here (issue 3362). A tool that is
 * already on in this conversation but unavailable shows off too, because it will not run.
 */
function toToolItems(
  tools: readonly ToolOption[],
  enabledToolNames: readonly string[],
  onChange: ((config: { key: string; value: boolean }) => void) | undefined,
): SubmenuItem[] {
  return tools.map((tool) => {
    if (tool.available === false) {
      return { key: tool.name, label: tool.title, checked: false, disabled: true, ...(tool.unavailableReason ? { reason: tool.unavailableReason } : {}) };
    }
    const isEnabled = enabledToolNames.includes(tool.name);
    // Issue 4335: there is no switch of its own for the Project Context builder; its row says where it is.
    const secondary = tool.name === 'internal_mcp' ? t('widgets.chat.plusChatButton.builderIncludes', 'Includes the Skills builder and the Project Context builder') : undefined;
    return { key: tool.name, label: tool.title, checked: isEnabled, ...(secondary !== undefined ? { secondary } : {}), onClick: () => onChange?.({ key: tool.name, value: !isEnabled }) };
  });
}

/** The Skills rows: a switch per skill, on when it is pinned to the conversation. */
function toSkillItems(skills: PlusChatButtonSkills | undefined): SubmenuItem[] {
  if (skills === undefined) return [];
  return skills.items.map((item) => ({
    key: `skill-${item.id}`,
    label: item.name,
    checked: item.pinned,
    onClick: () => skills.onToggle(item),
    ...(item.pending === true ? { pending: true } : {}),
    ...(item.argumentHint !== undefined ? { secondary: item.argumentHint } : {}),
  }));
}

/**
 * #3982: a toolkit whose TYPE the agent worker cannot run arrives with the type
 * catalogue's `unavailableReason`. Not attached yet: listed disabled with the
 * reason, so it cannot be attached. Already attached: the reason is shown and
 * the switch still works, so it can be taken off.
 */
function unavailableState(entity: unknown, checked: boolean): Pick<SubmenuItem, 'disabled' | 'reason'> {
  const row = entity as { unavailableReason?: unknown; availabilityPending?: unknown };
  if (row.availabilityPending === true) {
    // The verdict is still loading: not attachable yet, still removable.
    return checked ? {} : { disabled: true, reason: t('widgets.chat.plusChatButton.checkingAvailability', 'Checking whether this toolkit can run…') };
  }
  const reason = row.unavailableReason;
  if (typeof reason !== 'string') return {};
  return checked ? { reason } : { disabled: true, reason };
}

/** `agents`/`pipelines`/`toolkits`/`mcps` share the same "id/name -> selectable row" shape. */
function toEntityItems(
  list: readonly unknown[],
  kind: string,
  onSelect: (participant: unknown) => void,
  getState: PlusChatButtonEntitySubmenus['getParticipantMenuState'],
  showToggle = false,
): SubmenuItem[] {
  return list.map((entity, i) => {
    const item = entity as { id?: string | number; name?: string };
    const fallbackLabel = `${kind.charAt(0).toUpperCase()}${kind.slice(1)} ${i + 1}`;
    const state = getState?.(entity);
    return {
      key: `${kind}-${item.id ?? i}`,
      label: item.name ?? fallbackLabel,
      onClick: () => onSelect(entity),
      ...(showToggle ? { checked: state?.checked ?? false } : {}),
      ...(state?.pending === true ? { pending: true } : {}),
      ...unavailableState(entity, state?.checked === true),
    };
  });
}

/** Only called with a truthy `activeSubmenu` (the caller narrows `SubmenuKey | null` first), so it takes the non-null member directly — `switch-exhaustiveness-check` requires every `SubmenuKey` literal handled explicitly (a `default` alone isn't accepted by this project's config). Not exported — only `resolveActiveSubmenuView` below calls it; that's the one this file's own consumers (`PlusChatButton.tsx`) actually need. */
function buildSubmenuItems(input: {
  readonly activeSubmenu: SubmenuKey;
  readonly participants: readonly unknown[];
  readonly entities: PlusChatButtonEntitySubmenus;
  readonly availableTools: readonly ToolOption[];
  readonly enabledToolNames: readonly string[];
  readonly onInternalToolsConfigChange?: ((config: { key: string; value: boolean }) => void) | undefined;
  readonly onSelect: (participant: unknown) => void;
  readonly onToggle: (participant: unknown) => void;
  readonly skills: PlusChatButtonSkills | undefined;
}): SubmenuItem[] {
  const { activeSubmenu, participants, entities, availableTools, enabledToolNames, onInternalToolsConfigChange, onSelect, onToggle } = input;
  switch (activeSubmenu) {
    case 'agents':
      return toEntityItems(entities.agents ?? participants, 'agent', onSelect, entities.getParticipantMenuState);
    case 'pipelines':
      return toEntityItems(entities.pipelines ?? [], 'pipeline', onSelect, entities.getParticipantMenuState);
    case 'toolkits':
      return toEntityItems(entities.toolkits ?? [], 'toolkit', onToggle, entities.getParticipantMenuState, true);
    case 'mcps':
      return toEntityItems(entities.mcps ?? [], 'mcp', onToggle, entities.getParticipantMenuState, true);
    case 'skills':
      return toSkillItems(input.skills);
    case 'tools':
      return toToolItems(availableTools, enabledToolNames, onInternalToolsConfigChange);
    case 'attachments':
      return [];
  }
}

interface SubmenuCreateConfig {
  readonly showCreateNew: boolean;
  readonly onCreateNew: (() => void) | undefined;
  /** "Create Agent", "Create Pipeline", … — the row names what it creates (#6629). */
  readonly createLabel: string;
}

/**
 * The create row's label per category (#6629). The design names the entity
 * ("Create Agent") instead of the generic "Create new".
 */
function submenuCreateLabel(activeSubmenu: SubmenuKey): string {
  switch (activeSubmenu) {
    case 'agents':
      return t('widgets.chat.plusChatButton.createAgent', 'Create Agent');
    case 'pipelines':
      return t('widgets.chat.plusChatButton.createPipeline', 'Create Pipeline');
    case 'toolkits':
      return t('widgets.chat.plusChatButton.createToolkit', 'Create Toolkit');
    case 'mcps':
      return t('widgets.chat.plusChatButton.createMcp', 'Create MCP');
    case 'skills':
      return t('widgets.chat.plusChatButton.createSkill', 'Create Skill');
    case 'tools':
    case 'attachments':
      return t('widgets.chat.plusChatButton.createNewLabel', 'Create new');
  }
}

const CREATABLE_SUBMENUS = new Set<SubmenuKey>(['agents', 'pipelines', 'toolkits', 'mcps', 'skills']);

/** The categories with a create row. */
type CreatableSubmenu = 'agents' | 'pipelines' | 'toolkits' | 'mcps' | 'skills';

/**
 * One lookup instead of an OR-chain plus a 4-way ternary inlined in JSX.
 *
 * `showCreateNew` requires an actual handler, not just a creatable category.
 * It used to be `CREATABLE_SUBMENUS.has(...)` alone, so a composition root
 * that supplied entity lists but no `onCreateAgent`/`onCreatePipeline`/
 * `onCreateToolkit` still rendered a "Create new" row that did nothing when
 * clicked. A row that cannot act is worse than an absent one.
 */
function resolveSubmenuCreateConfig(
  activeSubmenu: SubmenuKey,
  onCreate: Readonly<Partial<Record<CreatableSubmenu, () => void>>>,
): SubmenuCreateConfig {
  const onCreateNew = activeSubmenu === 'attachments' || activeSubmenu === 'tools' ? undefined : onCreate[activeSubmenu];
  return {
    showCreateNew: CREATABLE_SUBMENUS.has(activeSubmenu) && onCreateNew !== undefined,
    onCreateNew,
    createLabel: submenuCreateLabel(activeSubmenu),
  };
}

/** The create row's label, or the generic one when no submenu is open. Kept out of the component for its complexity budget. */
export function createRowLabel(createConfig: SubmenuCreateConfig | undefined): string {
  return createConfig?.createLabel ?? t('widgets.chat.plusChatButton.createNewLabel', 'Create new');
}

interface ActiveSubmenuView {
  readonly items: SubmenuItem[];
  readonly createConfig: SubmenuCreateConfig | undefined;
}

/**
 * Combines `buildSubmenuItems`/`resolveSubmenuCreateConfig` behind the one
 * "is a submenu even open" null-check — split out purely to keep the
 * component itself under the §3.5 cyclomatic-complexity-12 budget (moves
 * both `activeSubmenu ? … : …` ternaries, plus every `??` default for the
 * caller-supplied lists, out of the component's own function scope).
 */
export function resolveActiveSubmenuView(
  activeSubmenu: SubmenuKey | null,
  params: {
    readonly participants: readonly unknown[] | undefined;
    readonly entities: PlusChatButtonEntitySubmenus | undefined;
    readonly availableTools: readonly ToolOption[];
    readonly enabledToolNames: readonly string[] | undefined;
    /** The modules to list; absent: every one of `availableTools`. */
    readonly offeredToolNames?: readonly string[] | undefined;
    readonly onInternalToolsConfigChange?: ((config: { key: string; value: boolean }) => void) | undefined;
    readonly onSelect: (participant: unknown) => void;
    readonly onToggle: (participant: unknown) => void;
    readonly onCreate: Readonly<Partial<Record<CreatableSubmenu, () => void>>>;
    readonly skills?: PlusChatButtonSkills | undefined;
  },
): ActiveSubmenuView {
  if (!activeSubmenu) return { items: [], createConfig: undefined };
  // Create Skill only when the composer offers it (a row that cannot act is worse than none).
  const { skills: createSkill, ...createOthers } = params.onCreate;
  const onCreate = params.skills?.onCreate === undefined || createSkill === undefined ? createOthers : { ...createOthers, skills: createSkill };
  const items = buildSubmenuItems({
    activeSubmenu,
    participants: params.participants ?? [],
    entities: params.entities ?? {},
    availableTools: params.availableTools.filter((tool) => params.offeredToolNames?.includes(tool.name) !== false),
    enabledToolNames: params.enabledToolNames ?? [],
    onInternalToolsConfigChange: params.onInternalToolsConfigChange,
    onSelect: params.onSelect,
    onToggle: params.onToggle,
    skills: params.skills,
  });
  return { items, createConfig: resolveSubmenuCreateConfig(activeSubmenu, onCreate) };
}
