import { useQueryClient } from '@tanstack/react-query';
import * as Clipboard from 'expo-clipboard';
import { useState } from 'react';
import { ActivityIndicator, Share, StyleSheet, TextInput, View } from 'react-native';

import {
  MAX_FEEDBACK_COMMENT,
  clearFeedback,
  feedbackErrorText,
  setFeedback,
  useFeedback,
  type FeedbackSummary,
  type Rating,
} from '@/api/queries/feedback';
import { queryKeys } from '@/api/queries/keys';
import { FONT_SCALE } from '@/constants/typeScale';
import { useDesign } from '@/design/DesignProvider';
import { ActionMenu, type ActionMenuItem } from '@/features/chat/ActionMenu';
import { codeBlockLabel, type ActionPlan, type MessageActionKey } from '@/features/chat/actions/messageActions';
import type { ChatMessage } from '@/features/chat/messageModel';
import { useShareOut } from '@/security/policy';
import { Button, haptic, ramp, Text, uiPlatform, type IconName } from '@/ui';
import { markdownToPlainText } from './plainText';
import type { ObjectId } from '@/api/ids';

export interface MessageActionsSheetProps {
  /** The message the sheet acts on; null hides it. */
  message: ChatMessage | null;
  plan: ActionPlan;
  projectId: ObjectId | null;
  onClose: () => void;
  onReadAloud?: (message: ChatMessage) => void;
  onRegenerate?: (message: ChatMessage) => void;
  /** Fork from here (client contract 1.11): a new chat with the history up to this message. */
  onFork?: (message: ChatMessage) => void;
  /** Open straight on the dislike comment (the action row's Dislike). */
  startWithDislike?: boolean;
}

/**
 * The actions of one message, in a bottom sheet: copy (the whole message, or
 * one code block), share, read aloud, like / dislike with an optional
 * comment, regenerate, fork from here. What is offered comes from `planActions`.
 */
export function MessageActionsSheet(props: MessageActionsSheetProps) {
  // Keyed by the message, so a sheet opened on another message starts fresh.
  return props.message ? <SheetBody key={`${props.message.key}:${props.startWithDislike ? 'd' : ''}`} {...props} message={props.message} /> : <ActionMenu visible={false} title="" items={[]} onClose={props.onClose} />;
}

const LABELS: Record<Exclude<MessageActionKey, 'copy_code' | 'like' | 'dislike'>, string> = {
  copy: 'Copy',
  copy_text: 'Copy as plain text',
  select_text: 'Select text',
  share: 'Share…',
  read_aloud: 'Read aloud',
  regenerate: 'Regenerate answer',
  fork: 'Fork from here',
};

const ICONS: Record<Exclude<MessageActionKey, 'like' | 'dislike'>, IconName> = {
  copy: 'copy',
  copy_text: 'copyText',
  copy_code: 'code',
  select_text: 'selectText',
  share: 'share',
  read_aloud: 'readAloud',
  regenerate: 'regenerate',
  fork: 'fork',
};

/**
 * The long-press menu of a message (docs/design-system.md §4.6), a bottom sheet with SF Symbol
 * / Material Symbol rows: copy (the whole message, or one code block), select a part of the text, share, read aloud,
 * regenerate; and, for a persisted answer on client contract 1.3, the rating (Good / Bad) with
 * an optional comment for a Bad one. What is offered comes from `planActions`.
 */
function SheetBody({ message, plan, projectId, onClose, onReadAloud, onRegenerate, onFork, startWithDislike = false }: MessageActionsSheetProps & { message: ChatMessage }) {
  const design = useDesign();
  const { colors, radius } = design;
  const queryClient = useQueryClient();
  const [selecting, setSelecting] = useState(false);
  const [note, setNote] = useState<string | null>(null);
  const rateable = plan.actions.includes('like');
  const feedback = useFeedback(projectId, message.id, rateable);
  const [summary, setSummary] = useState<FeedbackSummary | null>(null);
  const shown = summary ?? feedback.data ?? null;
  const [commentFor, setCommentFor] = useState<Rating | null>(startWithDislike && rateable ? -1 : null);
  const [comment, setComment] = useState('');
  const [saving, setSaving] = useState(false);
  // The comment field is prefilled with the stored feedback comment.
  const shareOut = useShareOut();

  const copy = async (text: string, what: string) => {
    try {
      await Clipboard.setStringAsync(text);
      haptic('copy');
      setNote(`${what} copied.`);
    } catch {
      setNote("Couldn't copy.");
    }
  };
  const share = async () => {
    try {
      await Share.share({ message: message.text });
      onClose();
    } catch {
      setNote("Couldn't open the share sheet.");
    }
  };
  const record = async (rating: Rating | null, text: string | null) => {
    if (projectId === null || message.id === null || saving) return;
    setSaving(true);
    setNote(null);
    try {
      const next = rating === null ? await clearFeedback(projectId, message.id) : await setFeedback(projectId, message.id, rating, text);
      setSummary(next);
      queryClient.setQueryData([...queryKeys.feedback(projectId), message.id], next);
      setCommentFor(null);
      setComment('');
      setNote(rating === null ? 'Feedback removed.' : rating === 1 ? 'Thanks for the feedback.' : 'Thanks. Your feedback was sent.');
    } catch (error) {
      setNote(feedbackErrorText(error));
    } finally {
      setSaving(false);
    }
  };
  const rate = (rating: Rating) => {
    haptic('feedbackLikeDislike');
    // Tapping the rating you already gave retracts it.
    if (shown?.mine?.rating === rating && commentFor === null) {
      void record(null, null);
      return;
    }
    if (rating === -1) {
      setCommentFor(-1);
      setComment(shown?.mine?.rating === -1 ? (shown.mine.comment ?? '') : '');
      return;
    }
    void record(1, null);
  };

  const rows: ActionMenuItem[] = [];
  for (const action of plan.actions) {
    switch (action) {
      case 'copy':
        rows.push({ key: 'copy', label: LABELS.copy, icon: ICONS.copy, onPress: () => void copy(message.text, 'Message') });
        break;
      case 'copy_text':
        rows.push({ key: 'copy_text', label: LABELS.copy_text, icon: ICONS.copy_text, onPress: () => void copy(markdownToPlainText(message.text), 'Text') });
        break;
      case 'copy_code':
        plan.codeBlocks.forEach((block, index) =>
          rows.push({
            key: `code-${index}`,
            label: codeBlockLabel(block, index, plan.codeBlocks.length),
            icon: ICONS.copy_code,
            onPress: () => void copy(block.code, 'Code'),
          }),
        );
        break;
      case 'select_text':
        rows.push({ key: 'select_text', label: LABELS.select_text, icon: ICONS.select_text, onPress: () => setSelecting(true) });
        break;
      case 'share':
        rows.push({ key: 'share', label: LABELS.share, icon: ICONS.share, onPress: () => void share() });
        break;
      case 'read_aloud':
        if (onReadAloud) {
          rows.push({
            key: 'read_aloud',
            startsGroup: rows.length > 0,
            label: LABELS.read_aloud,
            icon: ICONS.read_aloud,
            onPress: () => {
              onReadAloud(message);
              onClose();
            },
          });
        }
        break;
      case 'regenerate':
        if (onRegenerate) {
          rows.push({
            key: 'regenerate',
            startsGroup: rows.length > 0,
            label: LABELS.regenerate,
            icon: ICONS.regenerate,
            onPress: () => {
              onRegenerate(message);
              onClose();
            },
          });
        }
        break;
      case 'fork':
        if (onFork) {
          rows.push({
            key: 'fork',
            startsGroup: rows.length > 0 && !plan.actions.includes('regenerate'),
            label: LABELS.fork,
            icon: ICONS.fork,
            onPress: () => {
              onFork(message);
              onClose();
            },
          });
        }
        break;
      default:
        break;
    }
  }

  if (selecting) {
    return (
      <ActionMenu visible title="Select text" items={[]} closeTitle="Done" onClose={onClose}>
        <SelectableText text={message.role === 'assistant' ? markdownToPlainText(message.text) : message.text} />
      </ActionMenu>
    );
  }

  const header = (
    <>
      {plan.shareOutNote ? (
        <Text variant="subheadline" tone="secondary" maxFontSizeMultiplier={FONT_SCALE.body}>
          {plan.shareOutNote}
        </Text>
      ) : null}
      {rateable ? (
        <View style={styles.ratingRow}>
          {([1, -1] as Rating[]).map((rating) => {
            const active = shown?.mine?.rating === rating;
            return (
              <Button
                key={rating}
                title={rating === 1 ? 'Good' : 'Bad'}
                accessibilityLabel={rating === 1 ? 'Good answer' : 'Bad answer'}
                accessibilityHint={active ? 'Removes your rating' : undefined}
                accessibilityState={{ selected: active, disabled: saving || feedback.isLoading, busy: saving }}
                icon={rating === 1 ? 'like' : 'dislike'}
                variant={active ? 'filled' : 'tonal'}
                size="small"
                disabled={saving || feedback.isLoading}
                onPress={() => rate(rating)}
                style={styles.rating}
              />
            );
          })}
          {feedback.isLoading || saving ? <ActivityIndicator color={colors.accent} /> : null}
        </View>
      ) : null}
      {commentFor !== null ? (
        <View style={styles.comment}>
          <TextInput
            value={comment}
            onChangeText={setComment}
            placeholder="What was wrong? (optional)"
            placeholderTextColor={colors.textTertiary}
            accessibilityLabel="Feedback comment"
            contextMenuHidden={!shareOut}
            maxLength={MAX_FEEDBACK_COMMENT}
            multiline
            autoFocus
            maxFontSizeMultiplier={FONT_SCALE.input}
            style={[styles.input, { color: colors.textPrimary, borderColor: colors.separatorStrong, backgroundColor: colors.surfaceSunken, borderRadius: radius.sm }]}
          />
          <View style={styles.commentActions}>
            <Button title="Cancel" variant="plain" size="small" onPress={() => setCommentFor(null)} />
            <Button title="Send feedback" variant="filled" size="small" disabled={saving} onPress={() => void record(-1, comment)} />
          </View>
        </View>
      ) : null}
    </>
  );

  return (
    <ActionMenu visible title={message.role === 'assistant' ? 'Answer' : 'Message'} items={rows} onClose={onClose} header={header}>
      {note ? (
        <Text variant="subheadline" tone="secondary" accessibilityLiveRegion="polite" maxFontSizeMultiplier={FONT_SCALE.body}>
          {note}
        </Text>
      ) : null}
    </ActionMenu>
  );
}

/**
 * The text with the system's selection handles. On iOS only a text view selects a part (a
 * selectable `Text` copies all of it); on Android only a `Text` does (a read-only field cannot).
 */
function SelectableText({ text }: { text: string }) {
  const { colors } = useDesign();
  if (uiPlatform !== 'ios') {
    return (
      <Text variant="body" selectable testID="select-text">
        {text}
      </Text>
    );
  }
  return (
    <TextInput
      testID="select-text"
      value={text}
      multiline
      editable={false}
      scrollEnabled={false}
      accessibilityLabel={text}
      maxFontSizeMultiplier={FONT_SCALE.body}
      style={[styles.selectable, { color: colors.textPrimary }]}
    />
  );
}

const styles = StyleSheet.create({
  selectable: { ...ramp.body, padding: 0 },
  ratingRow: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 4 },
  rating: { flexGrow: 1 },
  comment: { gap: 6 },
  input: { ...ramp.subheadline, borderWidth: StyleSheet.hairlineWidth, minHeight: 64, maxHeight: 140, padding: 8 },
  commentActions: { flexDirection: 'row', justifyContent: 'flex-end', gap: 8 },
});
