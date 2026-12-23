/**
 * Ported from
 * `apps/elitea-ui/src/[fsd]/features/chat/lib/hooks/
 * useChatSkillMention.hooks.js` — drives the "~" skill-mention dropdown and
 * highlight for the chat input. Mirrors the chat "/" mention stack
 * (`useSlashMention`) but for a single-level "~skill" reference. Sources the
 * skills attached to the conversation's active agent participant (the server
 * resolves a `~Name` of those against the version itself), then — as the
 * desktop composer's "Project skills" — the project's other skills, which the
 * send names by id (`projectSkillIdsFor`) and the server reads under the
 * caller's permissions.
 *
 * **No skill-suggestion LIST component is ported in this unit** — the
 * baseline's own file list for this hook has no accompanying UI component
 * (unlike the "/" system's `SlashSuggestionList`/`ToolItem`/`ToolList`);
 * this hook only owns the state machine (`filteredItems`/`highlightedIndex`/
 * `onSelectSkill`). A future composition-root unit (C6) renders the actual
 * dropdown — `SkillMentionItem`'s `{name, description}` shape is
 * deliberately compatible with `shared/ui/MentionToolList`'s `MentionTool`
 * type, so that shared component is a natural (not mandatory) fit.
 *
 * **`activeParticipantDetails` param dropped, `fallbackAppVersionId`
 * substituted (disclosed).** The baseline reads `activeParticipantDetails
 * ?.version_details?.id` as a fallback when `activeParticipant.entity_settings
 * .version_id` is unpopulated (its own comment: "e.g. the agent editor's
 * test chat"). `activeParticipantDetails` there is a whole fetched-details
 * object with no equivalent type anywhere in this app yet. Rather than
 * inventing a `ParticipantDetails` shape this port doesn't otherwise need,
 * the fallback is taken as a plain `fallbackAppVersionId?: VersionId`
 * — the caller resolves it however it likes (e.g. from a details query it
 * already has) and passes just the one field this hook actually reads.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { RefObject } from 'react';

import { isUserInvocable, normaliseSkills } from '@/entities/skill';
import type { Skill, SkillWire } from '@/entities/skill';
import type { Participant } from '@/entities/participant';
import { useListApplicationSkills } from '@/shared/api/generated/skills/skills';
import type { SkillsList } from '@/shared/api/generated/model';

import { MentionPhase, SKILL_TRIGGER } from '../constants/mention.constants';
import type { MentionPhaseValue } from '../constants/mention.constants';
import { parseMentionRanges } from '../utils/instructionsMention.utils';
import { handleSkillListKey } from './skillMentionKeys';
import { skillArgumentHint } from './skillArgumentHint';
import { invocableEntries, useProjectSkillList } from './useProjectSkillList';
import { useSkillPins } from './useSkillPins';
import { untrustedSkillIds } from './useSkillPickerTrust';
import type { ProjectSkillEntry, ProjectSkillList } from './useProjectSkillList';
import type { MentionableItem, MentionRange } from '../utils/instructionsMention.utils';
import type { ChatInputHandle } from '../chatInputHandle';
import type { VersionId } from '@elitea/client-core/ids';

/**
 * A skill attached to the active agent participant's version, as surfaced to
 * the "~" dropdown. Deliberately compatible with `shared/ui/MentionToolList`'s
 * `MentionTool` (`{name, description?}`) — see this file's header. Not
 * exported beyond this module (knip: no outside consumer by name) — only
 * reachable via `ReturnType<typeof mentionHooks.useChatSkillMention>` once a
 * real cross-slice caller needs to name it directly.
 */
interface SkillMentionItem extends MentionableItem {
  readonly skillId: string;
  readonly description?: string | undefined;
  readonly isToolkit: false;
  /** One of the project's skills that the agent version does not carry: sent to the server by id (`payload.skills`), not resolved from the text. */
  readonly isProject: boolean;
  /** The skill is pinned to this conversation (a pinned skill is listed first). */
  readonly pinned?: boolean;
  /** The skill's text was written in another project and this project has not trusted it (A1.6): the model gets it as quoted data. */
  readonly untrusted?: boolean;
  /** The skill's `argument-hint` frontmatter (client contract 1.134): what to write after `~name`, shown beside it. */
  readonly argumentHint?: string;
}

/** A committed "~skill" reference found in the current input text. Not exported beyond this module — same rationale as `SkillMentionItem` above. */
interface CommittedSkillMention {
  readonly name: string;
}

/**
 * Baseline reads this value with `||`, not `??`
 * (`useChatSkillMention.hooks.js:38-39,44`) — a `version_id`/fallback of `0`
 * is treated as absent, same as `undefined`, so the fallback/`skip` guard
 * still engages. Returning `undefined` for `0` here (not just for
 * non-finite input) preserves that falsy-check semantics through the
 * `??`/`!== undefined` checks below.
 */
function toVersionIdNumber(value: string | number | undefined): number | undefined {
  if (value === undefined) return undefined;
  const parsed = typeof value === 'number' ? value : Number(value);
  return Number.isFinite(parsed) && parsed !== 0 ? parsed : undefined;
}

/** A skill's description and argument hint (client contract 1.134), each only when it has one. */
function optionalText(skill: { readonly description?: string | undefined; readonly argumentHint?: string | undefined }): Pick<SkillMentionItem, 'description' | 'argumentHint'> {
  return { ...(skill.description !== undefined ? { description: skill.description } : {}), ...(skill.argumentHint !== undefined ? { argumentHint: skill.argumentHint } : {}) };
}

/** The agent version's skills the menu offers: a skill whose frontmatter says `user-invocable: false` is left out (client contract 1.134, issue 3895). */
function toSkillMentionItems(skills: readonly Skill[]): SkillMentionItem[] {
  return skills
    .filter(isUserInvocable)
    .map(
      (skill): SkillMentionItem => ({
        name: skill.name,
        skillId: skill.id,
        isToolkit: false,
        isProject: false,
        ...optionalText(skill),
      }),
    )
    .sort((a, b) => a.name.localeCompare(b.name));
}

export interface DetectedMention {
  readonly anchor: number;
  readonly query: string;
}

/**
 * The `/skill` command (ADR-0050 amendment 1, A1.5): `/skill`, optionally followed by a space and the start of a
 * name, at the start of the text or of a line (so prose that mentions `/skill` does not open the picker), with the cursor at its end. It opens the same skill list `~`
 * does, and a pick writes the canonical `~name` token in its place, so the stored message never carries `/skill`.
 */
const SKILL_COMMAND_PATTERN = /(^|\n)(\/skill)(?:[ \t]+(\S*))?$/i;

/** `useChatSkillMention.hooks.js`'s own `detectMention` — a "~" trigger must be preceded by start-of-text or whitespace, and the fragment up to the cursor must be whitespace-free. `/skill <name>` is the same trigger spelled as a command. */
export function detectMention(text: string, cursorPos: number): DetectedMention | null {
  const upToCursor = text.slice(0, cursorPos);
  const anchor = upToCursor.lastIndexOf(SKILL_TRIGGER);
  if (anchor !== -1) {
    const prevChar = anchor > 0 ? text[anchor - 1] : '';
    const startsMention = prevChar === '' || prevChar === undefined || /\s/.test(prevChar);
    const fragment = upToCursor.slice(anchor + SKILL_TRIGGER.length);
    if (startsMention && !/\s/.test(fragment)) return { anchor, query: fragment };
  }
  const command = SKILL_COMMAND_PATTERN.exec(upToCursor);
  if (command === null) return null;
  return { anchor: command.index + (command[1] ?? '').length, query: command[3] ?? '' };
}

export interface UseChatSkillMentionParams {
  /** Imperative handle of whatever chat-textarea component renders the actual input — see `../chatInputHandle.ts`. */
  readonly chatInput: RefObject<ChatInputHandle | null>;
  /** The currently-selected conversation participant, or `null`/`undefined` if none. Skills are only sourced when this is an `'application'` participant. */
  readonly activeParticipant: Participant | null | undefined;
  /** Fallback app-version id when `activeParticipant.entitySettings.versionId` is unpopulated — see this file's header. */
  readonly fallbackAppVersionId?: VersionId | undefined;
  /** Fallback project id when `activeParticipant.entityMeta.projectId` is unpopulated. */
  readonly projectId?: string | undefined;
  /** The saved conversation, so the skills pinned to it are offered first (ADR-0050 amendment 1). */
  readonly conversationId?: string | undefined;
}

/** The agent version's skills first, then the project's other skills (not named like one of the version's, ignoring case), each group alphabetical. */
export function withProjectSkills(
  versionItems: readonly SkillMentionItem[],
  project: readonly ProjectSkillEntry[],
  pinnedIds: ReadonlySet<string> = new Set(),
): readonly SkillMentionItem[] {
  if (project.length === 0) return versionItems;
  const taken = new Set(versionItems.map((item) => item.name.trim().toLowerCase()));
  const extra = project
    .filter((skill) => !taken.has(skill.name.trim().toLowerCase()))
    .map((skill): SkillMentionItem => ({ name: skill.name, skillId: skill.id, isToolkit: false, isProject: true, ...optionalText(skill) }))
    // The conversation's pinned skills first (ADR-0050 amendment 1), then the rest, each group alphabetical.
    .sort((a, b) => Number(pinnedIds.has(String(b.skillId))) - Number(pinnedIds.has(String(a.skillId))) || a.name.localeCompare(b.name));
  return [...versionItems, ...extra];
}

/** A "~" that could start a mention: at the start or after whitespace, followed by a name. */
const SKILL_TRIGGER_PATTERN = new RegExp(`(^|\\s)${SKILL_TRIGGER}\\S`);

function hasSkillTrigger(text: string): boolean {
  return SKILL_TRIGGER_PATTERN.test(text);
}

/** The ids of the project skills `text` mentions as `~Name`, each once, in text order. */
function mentionedProjectSkillIds(text: string, items: readonly SkillMentionItem[]): readonly string[] {
  const byName = new Map(items.map((item) => [item.name, item]));
  const ids: string[] = [];
  for (const range of parseMentionRanges(text, items, SKILL_TRIGGER)) {
    const item = byName.get(text.slice(range.start + 1, range.end));
    if (item?.isProject === true && !ids.includes(item.skillId)) ids.push(item.skillId);
  }
  return ids;
}

export interface UseChatSkillMentionResult {
  /** The hint to show after `text` (see `skillArgumentHint`); the composer asks with its own current text. */
  readonly argumentHintFor: (text: string) => string | undefined;
  readonly skillPhase: MentionPhaseValue;
  /** An agent is active and at least one skill can be mentioned: the "~" picker can open with something in it. */
  readonly hasMentionableSkills: boolean;
  readonly filteredItems: readonly SkillMentionItem[];
  readonly committedMentions: readonly CommittedSkillMention[];
  readonly highlightedIndex: number;
  /** `cursor` is the caret after the change when the textarea has not moved it yet (a programmatic insert). */
  readonly onSkillInputChange: (value: string, cursor?: number) => void;
  readonly onSkillKeyDown: (event: { readonly key: string; preventDefault: () => void }) => void;
  readonly onSelectSkill: (item: SkillMentionItem) => void;
  readonly resetSkill: () => void;
  /** Pins a listed project skill to the conversation (the picker's "Pin to this conversation"); undefined without a saved conversation. Rejects with the server's refusal. */
  readonly pinSkill: ((item: Pick<SkillMentionItem, 'skillId'>) => Promise<void>) | undefined;
  /** The project skills the "+" menu's Skills submenu lists, each marked pinned (ADR-0050 amendment 3, decision 9); undefined for a participant that takes no skills. A new chat lists them too (issue 4059). */
  readonly pinnableSkills: readonly SkillMentionItem[] | undefined;
  /** Removes the conversation's pin of a project skill; undefined without a saved conversation. Rejects with the server's refusal. */
  readonly unpinSkill: ((item: Pick<SkillMentionItem, 'skillId'>) => Promise<void>) | undefined;
  readonly skillHighlightRanges: readonly MentionRange[];
  /** The ids of the project skills `text` mentions (`~Name`), each once: what the send puts in `payload.skills`. Empty when it names none; `null` when `text` has a "~" and the project's skills are not read yet (or the read failed), so the answer is not known — the send then awaits `resolveProjectSkillIds`. */
  readonly projectSkillIdsFor: (text: string) => readonly string[] | null;
  /** `projectSkillIdsFor` after reading the project's skills if they are not loaded; rejects when they cannot be read. */
  readonly resolveProjectSkillIds: (text: string) => Promise<readonly string[]>;
}

/** `projectSkillIdsFor`/`resolveProjectSkillIds` of the hook's result: see `UseChatSkillMentionResult`. */
function useProjectSkillIds(
  isAgent: boolean,
  projectSkills: ProjectSkillList,
  versionItems: readonly SkillMentionItem[],
  mentionableItems: readonly SkillMentionItem[],
): Pick<UseChatSkillMentionResult, 'projectSkillIdsFor' | 'resolveProjectSkillIds'> {
  // Not an agent: nothing is sent by id, so the answer is always known.
  const ready = !isAgent || projectSkills.ready;
  const resolveProject = projectSkills.resolve;
  const projectSkillIdsFor = useCallback(
    (text: string): readonly string[] | null => (ready || !hasSkillTrigger(text) ? mentionedProjectSkillIds(text, mentionableItems) : null),
    [ready, mentionableItems],
  );
  const resolveProjectSkillIds = useCallback(
    async (text: string): Promise<readonly string[]> => {
      const known = projectSkillIdsFor(text);
      if (known !== null) return known;
      return mentionedProjectSkillIds(text, withProjectSkills(versionItems, invocableEntries(await resolveProject())));
    },
    [projectSkillIdsFor, versionItems, resolveProject],
  );
  return { projectSkillIdsFor, resolveProjectSkillIds };
}

/** An agent, a model, and a chat with no active participant (a model chat) take project skills; a toolkit or a person does not. */
function canUseSkills(participant: Participant | null | undefined): boolean {
  const kind = participant?.entityName;
  return participant == null || kind === 'application' || kind === 'llm' || kind === 'dummy';
}

/** `items` marked pinned and untrusted, for the picker's badge and pin action. */
function markItems(items: readonly SkillMentionItem[], pinnedIds: ReadonlySet<string>, untrustedIds: ReadonlySet<string>): readonly SkillMentionItem[] {
  return items.map((item) => (item.isProject ? { ...item, pinned: pinnedIds.has(item.skillId), untrusted: untrustedIds.has(item.skillId) } : item));
}

export function useChatSkillMention({ chatInput, activeParticipant, fallbackAppVersionId, projectId, conversationId }: UseChatSkillMentionParams): UseChatSkillMentionResult {
  const [inputContent, setInputContent] = useState('');
  const [phase, setPhase] = useState<MentionPhaseValue>(MentionPhase.Idle);
  const [itemQuery, setItemQuery] = useState('');
  const [highlightedIndex, setHighlightedIndex] = useState(0);
  const mentionAnchorRef = useRef<number | null>(null);

  const isAgent = activeParticipant?.entityName === 'application';
  // A model chat takes project skills too (ADR-0050 amendment 1, A1.4): the project's skills are offered for an
  // agent and for a participant that is only a model, never for a toolkit or a person.
  const canUseProjectSkills = canUseSkills(activeParticipant);
  // entitySettings.versionId is not always populated (e.g. the agent editor's
  // test chat), so fall back to the caller-supplied fallbackAppVersionId.
  const appVersionId = toVersionIdNumber(activeParticipant?.entitySettings?.versionId) ?? toVersionIdNumber(fallbackAppVersionId);
  const participantProjectId = activeParticipant?.entityMeta?.projectId ?? projectId;
  const skillsEnabled = isAgent && participantProjectId !== undefined && appVersionId !== undefined;

  const applicationSkillsQuery = useListApplicationSkills(participantProjectId ?? '', appVersionId ?? 0, { query: { enabled: skillsEnabled } });

  // The project's skills are read when an agent's composer mounts, so a typed
  // or pasted `~Name` resolves without the menu ever opening. They belong to
  // the CONVERSATION's project, which is the one the send's route reads them
  // from, not to the agent's own (possibly public) project.
  const projectSkills = useProjectSkillList(projectId, canUseProjectSkills);
  const { pins, ids: pinnedIds, pin: pinSkill, unpin: unpinSkill } = useSkillPins(projectId, conversationId);

  const versionItems = useMemo<readonly SkillMentionItem[]>(() => {
    // See `applicationParticipants.ts`'s header (this app's established
    // convention) for why `.data.data` is cast rather than narrowed — the
    // error-envelope arm is unreachable here (eliteaFetch throws instead).
    const wire = applicationSkillsQuery.data?.data as SkillsList | undefined;
    if (!wire) return [];
    // `wire.items` (the generated, snake_case `Skill` zod type) is structurally
    // the same shape as `entities/skill`'s hand-written `SkillWire` (verified
    // field-for-field against `skill.zod.ts`) — cast rather than re-declared,
    // matching this app's established "cast at the wire boundary" convention
    // (e.g. `entities/participant`'s `applicationParticipants.ts` header).
    return toSkillMentionItems(normaliseSkills(wire.items as unknown as readonly SkillWire[]));
  }, [applicationSkillsQuery.data]);

  const projectEntries = projectSkills.entries;
  const mentionableItems = useMemo(() => withProjectSkills(versionItems, invocableEntries(projectEntries), pinnedIds), [versionItems, projectEntries, pinnedIds]);

  const resetSkill = useCallback(() => {
    mentionAnchorRef.current = null;
    setPhase(MentionPhase.Idle);
    setItemQuery('');
  }, []);

  const onSkillInputChange = useCallback(
    (value: string, cursor?: number) => {
      setInputContent(value);
      if (!value) {
        resetSkill();
        return;
      }
      const cursorPos = cursor ?? chatInput.current?.getCursorPosition() ?? value.length;
      const detected = detectMention(value, cursorPos);
      if (!detected) {
        resetSkill();
        return;
      }
      mentionAnchorRef.current = detected.anchor;
      setPhase(MentionPhase.Items);
      setItemQuery(detected.query);
    },
    [chatInput, resetSkill],
  );

  const matchingItems = useMemo<readonly SkillMentionItem[]>(() => {
    if (!mentionableItems.length) return [];
    if (!itemQuery) return mentionableItems;
    return mentionableItems.filter((item) => item.name.toLowerCase().includes(itemQuery.toLowerCase()));
  }, [mentionableItems, itemQuery]);
  const untrustedIds = useMemo(() => untrustedSkillIds(pins, projectEntries), [pins, projectEntries]);
  const filteredItems = useMemo(() => markItems(matchingItems, pinnedIds, untrustedIds), [matchingItems, pinnedIds, untrustedIds]);
  const pinnableSkills = useMemo(
    () =>
      !canUseProjectSkills
        ? undefined
        : markItems(withProjectSkills(versionItems, invocableEntries(projectEntries, pinnedIds), pinnedIds).filter((item) => item.isProject), pinnedIds, untrustedIds),
    [canUseProjectSkills, versionItems, projectEntries, pinnedIds, untrustedIds],
  );

  useEffect(() => {
    setHighlightedIndex(0);
  }, [phase, matchingItems]);

  const onSelectSkill = useCallback(
    (item: SkillMentionItem) => {
      const ref = chatInput.current;
      if (ref) {
        const content = ref.getInputContent() ?? inputContent;
        const anchor = mentionAnchorRef.current ?? content.length;
        const cursorPos = ref.getCursorPosition() ?? content.length;
        const replacement = SKILL_TRIGGER + item.name + ' ';
        ref.replaceRange(anchor, cursorPos, replacement);
        setInputContent(content.slice(0, anchor) + replacement + content.slice(cursorPos));
      }
      resetSkill();
    },
    [chatInput, inputContent, resetSkill],
  );

  const onSkillKeyDown = useCallback(
    (event: { readonly key: string; preventDefault: () => void }) => {
      if (phase !== MentionPhase.Items) return;
      handleSkillListKey(event, { items: filteredItems, highlightedIndex, setHighlightedIndex, onSelect: onSelectSkill, onClose: resetSkill });
    },
    [phase, filteredItems, highlightedIndex, onSelectSkill, resetSkill],
  );

  const argumentHintFor = useCallback((text: string) => skillArgumentHint(text, mentionableItems), [mentionableItems]);
  const { projectSkillIdsFor, resolveProjectSkillIds } = useProjectSkillIds(canUseProjectSkills, projectSkills, versionItems, mentionableItems);

  const skillHighlightRanges = useMemo(() => parseMentionRanges(inputContent, mentionableItems, SKILL_TRIGGER), [inputContent, mentionableItems]);

  const committedMentions = useMemo<readonly CommittedSkillMention[]>(
    () => skillHighlightRanges.map((range) => ({ name: inputContent.slice(range.start + 1, range.end) })),
    [skillHighlightRanges, inputContent],
  );

  return {
    argumentHintFor,
    skillPhase: phase,
    hasMentionableSkills: canMentionSkills(canUseProjectSkills, mentionableItems),
    filteredItems,
    committedMentions,
    highlightedIndex,
    onSkillInputChange,
    onSkillKeyDown,
    onSelectSkill,
    resetSkill,
    pinSkill,
    pinnableSkills,
    unpinSkill,
    skillHighlightRanges,
    projectSkillIdsFor,
    resolveProjectSkillIds,
  };
}

/** An agent is active and at least one skill can be mentioned. */
function canMentionSkills(canUse: boolean, items: readonly SkillMentionItem[]): boolean {
  return canUse && items.length > 0;
}
