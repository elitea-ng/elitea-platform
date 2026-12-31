import { useState } from 'react';
import { ActivityIndicator, Linking, Pressable, StyleSheet, View } from 'react-native';

import { DefaultAvatarGlyph } from '@/features/chat/DefaultAvatarGlyph';
import { FONT_SCALE } from '@/constants/typeScale';
import { isWebToolkitName, toolWords, type ToolStep } from '@/features/chat/toolActivity';
import { useDesign } from '@/design/DesignProvider';
import { Icon, pressedOverlay, ripple, Text, uiPlatform, type IconName, type TextTone } from '@/ui';

/**
 * The tool steps of one answer, inside its bubble (docs/design-system.md §4.7): a sunken card
 * whose disclosure row ("Used 3 tools · 4.2s", 44 pt) opens one row per call, grouped under
 * the sub-agent that ran it; expanded while the answer streams. A row shows the tool, its
 * status as a symbol AND a word (never colour alone) and opens the call's input and output.
 */

/**
 * The tool name a parent calls a saved child agent or pipeline by: a digest of the two GUIDs
 * (`SavedApplicationCallName` in elitea-main), or two numbers in a chat from before the GUIDs.
 */
const SAVED_CHILD_TOOL_NAME = /^elitea_agent_(?:[0-9a-f]{24}|\d+_v_\d+)$/;

/**
 * "<toolkit> · <tool>". The frames' `metadata.display_name` is the TOOLKIT's
 * display name (the SDK sets it per toolkit), so it names the toolkit when
 * present; the tool is always named by `tool_name`, as the web app does. The web toolkit's
 * tools read as words ("Web search"), without the toolkit's name in front.
 */
export function toolLabel(step: Pick<ToolStep, 'name' | 'displayName' | 'toolkit'> & Partial<Pick<ToolStep, 'inputs' | 'output'>>): string {
  const byModel = modelLoadedSkill(step);
  if (byModel !== null) return `Skill: ${byModel}, used by the model`;
  const notFound = notFoundInstructions(step);
  if (notFound !== null) return notFound;
  const toolkit = step.displayName ?? step.toolkit;
  // #4019: a saved child agent is called by its selector
  // (`elitea_agent_<24 hex digits>`), an internal id: name the agent.
  if (SAVED_CHILD_TOOL_NAME.test(step.name)) return `Agent: ${toolkit ?? 'saved agent'}`;
  const words = toolWords(step.name);
  const tool = words?.label ?? step.name;
  return toolkit && !(words && isWebToolkitName(toolkit)) ? `${toolkit} · ${tool}` : tool;
}

/** A JSON object out of a step's text, or null. */
function jsonObject(text: string | null | undefined): Record<string, unknown> | null {
  if (typeof text !== 'string') return null;
  try {
    const parsed: unknown = JSON.parse(text);
    return parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

/**
 * ADR-0050 amendment 3, decision 7: the skill a `load_skill` call loaded from the project's
 * catalogue (its result says `loaded_by_model`), by name; null for any other step. A cut
 * output that no longer parses reads as an ordinary step.
 */
export function modelLoadedSkill(step: Pick<ToolStep, 'name'> & Partial<Pick<ToolStep, 'inputs' | 'output'>>): string | null {
  if (step.name !== 'load_skill' || jsonObject(step.output)?.['loaded_by_model'] !== true) return null;
  const skill = jsonObject(step.inputs)?.['skill'];
  return typeof skill === 'string' && skill.trim() !== '' ? skill.trim() : 'a project skill';
}

/**
 * What a `load_skill` or `read_project_context` call that found nothing says (#4103): its result
 * has the status `not_found` and no error, because it is an expected answer. Null for other steps.
 */
function notFoundInstructions(step: Pick<ToolStep, 'name'> & Partial<Pick<ToolStep, 'inputs' | 'output'>>): string | null {
  if ((step.name !== 'load_skill' && step.name !== 'read_project_context') || jsonObject(step.output)?.['status'] !== 'not_found') return null;
  if (step.name === 'read_project_context') return 'Project context: not configured';
  const skill = jsonObject(step.inputs)?.['skill'];
  return typeof skill === 'string' && skill.trim() !== '' ? `Skill not found: ${skill.trim()}` : 'Skill not found';
}

const STATUS_WORD: Record<ToolStep['status'], string> = {
  running: 'running',
  done: 'done',
  error: 'failed',
  needs_auth: 'needs sign-in',
  waiting: 'waiting for approval',
};

/** The status symbol of a finished or waiting step; a running one shows a spinner. Never colour alone: the label says it too. */
const STATUS_TONE: Record<Exclude<ToolStep['status'], 'running'>, TextTone> = {
  done: 'success',
  error: 'danger',
  needs_auth: 'warning',
  waiting: 'accent',
};

const STATUS_ICON: Record<Exclude<ToolStep['status'], 'running'>, IconName> = {
  done: 'checkCircle',
  error: 'errorCircle',
  needs_auth: 'warning',
  waiting: 'pauseCircle',
};

/** A step's status in words: a paused call says what it waits for. */
export function statusWord(step: Pick<ToolStep, 'status' | 'waitingFor'>): string {
  return step.status === 'waiting' && step.waitingFor === 'answer' ? 'waiting for your answer' : STATUS_WORD[step.status];
}

/**
 * The pull request a cloud thread's `open_pull_request` opened (ADR-0034 decision 10), so the
 * row can open it without the answer repeating the link. Only an `https:` URL of an `ok` result.
 */
/**
 * The forge page a cloud thread's `git_push` or `open_pull_request` produced (ADR-0034 decision
 * 10, amended 2026-10-26): a pushed branch, a GitHub pull request or a GitLab merge request, read
 * from the tool's own JSON answer. Only an `https:` URL of an `ok` answer is a link.
 */
export interface ForgeLink {
  url: string;
  label: string;
}

function forgeLabel(name: string, parsed: { forge?: unknown; branch?: unknown; pull_request?: unknown }): string | null {
  if (name === 'git_push') return typeof parsed.branch === 'string' ? `Open branch ${parsed.branch}` : null;
  const number = typeof parsed.pull_request === 'number' ? parsed.pull_request : null;
  if (parsed.forge === 'gitlab') return number === null ? 'Open the merge request' : `Open merge request !${number}`;
  return number === null ? 'Open the pull request' : `Open pull request #${number}`;
}

export function openedForgeLink(step: Pick<ToolStep, 'name' | 'status' | 'output'>): ForgeLink | null {
  if ((step.name !== 'open_pull_request' && step.name !== 'git_push') || step.status !== 'done' || step.output === null) return null;
  try {
    const parsed = JSON.parse(step.output) as { status?: unknown; url?: unknown; pull_request?: unknown; forge?: unknown; branch?: unknown } | null;
    if (parsed?.status !== 'ok' || typeof parsed.url !== 'string' || !parsed.url.startsWith('https://')) return null;
    const label = forgeLabel(step.name, parsed);
    return label === null ? null : { url: parsed.url, label };
  } catch {
    return null;
  }
}

/** The wall time the calls covered (first start to last end), when known. */
export function toolsDurationMs(steps: readonly ToolStep[]): number | null {
  const starts = steps.map((s) => s.startedAt).filter((t): t is number => t !== null);
  const ends = steps.map((s) => s.endedAt).filter((t): t is number => t !== null);
  if (starts.length === 0 || ends.length === 0) return null;
  const span = Math.max(...ends) - Math.min(...starts);
  return span >= 0 ? span : null;
}

export function formatDuration(ms: number): string {
  if (ms < 1000) return `${Math.max(0, Math.round(ms))}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  const minutes = Math.floor(ms / 60_000);
  return `${minutes}m ${Math.round((ms % 60_000) / 1000)}s`;
}

export function toolsSummary(steps: readonly ToolStep[]): string {
  const count = steps.length === 1 ? 'Used 1 tool' : `Used ${steps.length} tools`;
  const ms = toolsDurationMs(steps);
  return ms === null ? count : `${count} · ${formatDuration(ms)}`;
}

/** Steps grouped by the sub-agent that ran them (null: the answering agent), first-seen order. */
export function groupByAgent(steps: readonly ToolStep[]): { agent: string | null; avatar: string | null; steps: ToolStep[] }[] {
  const groups: { agent: string | null; avatar: string | null; steps: ToolStep[] }[] = [];
  for (const step of steps) {
    const group = groups.find((g) => g.agent === step.parentAgent);
    if (group) group.steps.push(step);
    else groups.push({ agent: step.parentAgent, avatar: step.parentAvatar ?? null, steps: [step] });
  }
  return groups;
}

export function ToolActivity({
  steps,
  streaming = false,
  onOpen,
}: {
  steps: readonly ToolStep[];
  streaming?: boolean;
  onOpen: (step: ToolStep) => void;
}) {
  const design = useDesign();
  const { colors, radius } = design;
  const [expanded, setExpanded] = useState(false);
  if (steps.length === 0) return null;
  const open = expanded || streaming;
  const summary = toolsSummary(steps);
  const running = steps.some((s) => s.status === 'running');
  const failed = steps.some((s) => s.status === 'error');
  const pressed = (on: boolean) => (on && uiPlatform === 'ios' ? { backgroundColor: pressedOverlay(design) } : null);
  return (
    <View style={[styles.card, { backgroundColor: colors.surfaceSunken, borderRadius: radius.md }]}>
      <Pressable
        accessibilityRole="button"
        accessibilityLabel={summary}
        accessibilityState={{ expanded: open }}
        accessibilityHint={open ? 'Hides the tool calls' : 'Shows the tool calls'}
        disabled={streaming}
        onPress={() => setExpanded((v) => !v)}
        android_ripple={ripple(design)}
        style={({ pressed: on }) => [styles.summaryRow, pressed(on)]}>
        {running ? (
          <ActivityIndicator size="small" color={colors.accent} />
        ) : (
          <Icon name={failed ? 'errorCircle' : 'tool'} size={18} tone={failed ? 'danger' : 'secondary'} />
        )}
        <Text variant="callout" tone="secondary" maxFontSizeMultiplier={FONT_SCALE.control} style={styles.flex}>
          {summary}
        </Text>
        {streaming ? null : <Icon name={open ? 'chevronDown' : 'chevronRight'} size={14} tone="tertiary" weight="semibold" />}
      </Pressable>
      {open
        ? groupByAgent(steps).map((group) => (
            <View key={group.agent ?? '-'} style={[styles.group, { borderTopColor: colors.separator }]}>
              {group.agent ? (
                <View style={styles.agentRow}>
                  {group.avatar !== null ? <DefaultAvatarGlyph avatarKey={group.avatar} /> : null}
                  <Text variant="caption" tone="secondary" maxFontSizeMultiplier={FONT_SCALE.control} numberOfLines={1} style={styles.agentName}>
                    {group.agent}
                  </Text>
                </View>
              ) : null}
              {group.steps.map((step) => (
                <Pressable
                  key={step.id}
                  accessibilityRole="button"
                  accessibilityLabel={`${toolLabel(step)}, ${statusWord(step)}`}
                  accessibilityHint="Shows the input and output"
                  onPress={() => onOpen(step)}
                  android_ripple={ripple(design)}
                  style={({ pressed: on }) => [styles.step, pressed(on)]}>
                  {step.status === 'running' ? (
                    <ActivityIndicator size="small" color={colors.accent} />
                  ) : (
                    <Icon name={STATUS_ICON[step.status]} size={18} tone={STATUS_TONE[step.status]} />
                  )}
                  <View style={styles.flex}>
                    <Text variant="callout" maxFontSizeMultiplier={FONT_SCALE.control} numberOfLines={1}>
                      {toolLabel(step)}
                    </Text>
                    <Text variant="caption" tone={step.status === 'error' ? 'danger' : 'secondary'} maxFontSizeMultiplier={FONT_SCALE.control} numberOfLines={1}>
                      {statusWord(step)}
                    </Text>
                  </View>
                  <Icon name="chevronRight" size={14} tone="tertiary" weight="semibold" />
                </Pressable>
              )).flatMap((row, index) => {
                const link = openedForgeLink(group.steps[index]!);
                if (link === null) return [row];
                const { label } = link;
                return [
                  row,
                  <Pressable
                    key={`${group.steps[index]!.id}-pr`}
                    accessibilityRole="link"
                    accessibilityLabel={label}
                    onPress={() => void Linking.openURL(link.url)}
                    android_ripple={ripple(design)}
                    style={({ pressed: on }) => [styles.step, pressed(on)]}>
                    <Icon name="tool" size={18} tone="accent" />
                    <Text variant="callout" tone="accent" maxFontSizeMultiplier={FONT_SCALE.control} numberOfLines={1} style={styles.flex}>
                      {label}
                    </Text>
                  </Pressable>,
                ];
              })}
            </View>
          ))
        : null}
    </View>
  );
}

const styles = StyleSheet.create({
  card: { overflow: 'hidden', marginTop: 2, borderCurve: 'continuous' },
  summaryRow: { flexDirection: 'row', alignItems: 'center', gap: 10, minHeight: 44, paddingHorizontal: 12, paddingVertical: 8 },
  group: { borderTopWidth: StyleSheet.hairlineWidth },
  agentRow: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingHorizontal: 12, paddingTop: 8 },
  agentName: { fontWeight: '600', flex: 1 },
  step: { flexDirection: 'row', alignItems: 'center', gap: 10, minHeight: 44, paddingHorizontal: 12, paddingVertical: 6 },
  flex: { flex: 1 },
});
