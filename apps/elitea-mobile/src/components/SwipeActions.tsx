import { useEffect, useState, type ReactNode } from 'react';
import { Animated, PanResponder, Pressable, StyleSheet, View, type AccessibilityActionEvent } from 'react-native';

import type { SwipeRowA11y } from '@/components/SwipeToDelete';
import { useDesign } from '@/design/DesignProvider';
import { haptic, Icon, Text, type IconName } from '@/ui';

/**
 * A list row with swipe actions (docs/design-system.md §4.11), core PanResponder and Animated
 * like `SwipeToDelete`:
 * - `leading` (drag right; iOS only in the Chats list): a toggle such as Pin. Past the
 *   threshold the row springs back and the action runs; the row stays.
 * - `trailing` (drag left): a removal such as Delete.
 * - `trailingPrimary` (drag left): the milder way to clear a row, such as Archive.
 * With both, a short drag opens the row on two buttons (a tap on the row closes it), and a full
 * swipe runs the primary one, never Delete. With one, a drag past the threshold runs it.
 * Then the row slides out; when the action resolves false (cancelled, failed) it slides back.
 * Crossing a threshold plays the swipe haptic once (§1.10). Vertical drags stay with the list.
 *
 * Every swipe action, plus `extra` actions (Rename), is also a named accessibility action on
 * the row's own accessible element (through `children`), because swipes are invisible to
 * VoiceOver and TalkBack; the same actions are in the row's long-press menu.
 */

export interface RowAction {
  /** The accessibility action name (`pin`, `rename`, `delete`). */
  name: string;
  /** What VoiceOver/TalkBack and the swipe background say ("Pin", "Unpin", "Delete"). */
  label: string;
  icon: IconName;
  /** Runs the action; a trailing (removing) action resolves true when the row went away. */
  run: () => Promise<boolean> | void;
}

export const SWIPE_ACTION_FRACTION = 0.3;
/** With two trailing buttons: how far a full swipe goes, as a part of the row's width. */
export const SWIPE_FULL_FRACTION = 0.6;
/** The width of one trailing button. */
export const SWIPE_BUTTON_WIDTH = 84;
const FLING_VELOCITY = 0.8;
const START_SLOP = 12;

interface Bound {
  leading: RowAction | null;
  primary: RowAction | null;
  trailing: RowAction | null;
  setBusy: (busy: boolean) => void;
  setOpen: (open: boolean) => void;
  setFull: (full: boolean) => void;
}

interface Controller {
  offset: Animated.Value;
  leadOpacity: Animated.AnimatedInterpolation<number>;
  trailOpacity: Animated.AnimatedInterpolation<number>;
  width: number;
  busy: boolean;
  armed: boolean;
  now: Bound;
  responder: ReturnType<typeof PanResponder.create>;
  /** Hands the row's current actions and state setters to the gesture. */
  bind: (now: Bound) => void;
  measure: (width: number) => void;
  close: () => void;
  runTrailing: (action: RowAction | null) => Promise<void>;
  runLeading: () => Promise<void>;
}

/** The one open row: another row's swipe, or a tap on this one, closes it. */
let openRow: Controller | null = null;

function createController(): Controller {
  const moveTo = (toValue: number) => Animated.spring(ctl.offset, { toValue, useNativeDriver: true, overshootClamping: true }).start();
  const two = () => ctl.now.primary !== null && ctl.now.trailing !== null;
  const left = () => ctl.now.primary ?? ctl.now.trailing;
  const past = (dx: number) => Math.abs(dx) > ctl.width * (dx < 0 && two() ? SWIPE_FULL_FRACTION : SWIPE_ACTION_FRACTION);
  const offset = new Animated.Value(0);
  const ctl: Controller = {
    offset,
    leadOpacity: offset.interpolate({ inputRange: [0, 1], outputRange: [0, 1], extrapolate: 'clamp' }),
    trailOpacity: offset.interpolate({ inputRange: [-1, 0], outputRange: [1, 0], extrapolate: 'clamp' }),
    width: 1,
    busy: false,
    armed: false,
    now: { leading: null, primary: null, trailing: null, setBusy: () => {}, setOpen: () => {}, setFull: () => {} },
    bind: (now) => {
      ctl.now = now;
    },
    measure: (width) => {
      ctl.width = Math.max(1, width);
    },
    close: () => {
      if (openRow === ctl) openRow = null;
      ctl.now.setOpen(false);
      ctl.now.setFull(false);
      moveTo(0);
    },
    runLeading: async () => {
      const action = ctl.now.leading;
      if (action === null || ctl.busy) return;
      ctl.busy = true;
      ctl.now.setBusy(true);
      try {
        await action.run();
      } catch {
        // The action reports its own failure.
      }
      ctl.busy = false;
      ctl.now.setBusy(false);
    },
    runTrailing: async (action) => {
      if (action === null || ctl.busy) return;
      ctl.busy = true;
      ctl.now.setBusy(true);
      let removed = false;
      try {
        removed = (await action.run()) === true;
      } catch {
        removed = false;
      }
      ctl.busy = false;
      ctl.now.setBusy(false);
      if (!removed) ctl.close();
    },
    responder: PanResponder.create({
      onMoveShouldSetPanResponder: (_, g) =>
        !ctl.busy &&
        Math.abs(g.dx) > Math.abs(g.dy) * 1.5 &&
        ((g.dx < -START_SLOP && left() !== null) || (g.dx > START_SLOP && ctl.now.leading !== null)),
      onPanResponderGrant: () => {
        openRow?.close();
        ctl.armed = false;
      },
      onPanResponderMove: (_, g) => {
        const dx = g.dx < 0 ? (left() ? g.dx : 0) : ctl.now.leading ? g.dx : 0;
        ctl.offset.setValue(dx);
        const armed = past(dx);
        if (armed && !ctl.armed) haptic('swipeActionThreshold');
        if (armed !== ctl.armed) ctl.now.setFull(armed && dx < 0 && two());
        ctl.armed = armed;
      },
      onPanResponderRelease: (_, g) => {
        const flungLeft = g.vx < -FLING_VELOCITY;
        if (left() !== null && g.dx < 0 && (past(g.dx) || (flungLeft && !two()))) {
          Animated.timing(ctl.offset, { toValue: -ctl.width, duration: 160, useNativeDriver: true }).start(() => {
            void ctl.runTrailing(left());
          });
          return;
        }
        if (two() && g.dx < 0 && (-g.dx > SWIPE_BUTTON_WIDTH || flungLeft)) {
          openRow = ctl;
          ctl.now.setOpen(true);
          moveTo(-2 * SWIPE_BUTTON_WIDTH);
          return;
        }
        moveTo(0);
        if (ctl.now.leading !== null && g.dx > 0 && (past(g.dx) || g.vx > FLING_VELOCITY)) void ctl.runLeading();
      },
      onPanResponderTerminate: () => ctl.close(),
    }),
  };
  return ctl;
}

export function SwipeActions({
  leading = null,
  trailing = null,
  trailingPrimary = null,
  extra = [],
  radius,
  testID,
  children,
}: {
  leading?: RowAction | null;
  trailing?: RowAction | null;
  /** Shown beside `trailing`, and what a full swipe does (Archive). */
  trailingPrimary?: RowAction | null;
  /** Actions with no swipe (Rename): accessibility actions only, next to the swipe ones. */
  extra?: readonly RowAction[];
  /** A row that is a card of its own (Home): its corners, and no ground of the row's own at rest. */
  radius?: number;
  testID?: string;
  children: (a11y: SwipeRowA11y) => ReactNode;
}) {
  const { colors } = useDesign();
  const [ctl] = useState(createController);
  const [busy, setBusy] = useState(false);
  const [open, setOpen] = useState(false);
  const [full, setFull] = useState(false);
  useEffect(() => {
    ctl.bind({ leading, primary: trailingPrimary, trailing, setBusy, setOpen, setFull });
  }, [ctl, leading, trailingPrimary, trailing]);
  useEffect(
    () => () => {
      if (openRow === ctl) openRow = null;
    },
    [ctl],
  );

  const all = [leading, ...extra, trailingPrimary, trailing].filter((a): a is RowAction => a !== null);
  const onAction = (event: AccessibilityActionEvent) => {
    const name = event.nativeEvent.actionName;
    if (ctl.busy) return;
    if (leading && name === leading.name) void ctl.runLeading();
    else if (trailing && name === trailing.name) void ctl.runTrailing(trailing);
    else if (trailingPrimary && name === trailingPrimary.name) void ctl.runTrailing(trailingPrimary);
    else void extra.find((a) => a.name === name)?.run();
  };
  const a11y: SwipeRowA11y = {
    accessibilityActions: all.length > 0 ? all.map((a) => ({ name: a.name, label: a.label })) : undefined,
    onAccessibilityAction: all.length > 0 ? onAction : undefined,
    accessibilityState: busy ? { busy: true } : undefined,
  };
  const swipeable = leading !== null || trailing !== null || trailingPrimary !== null;
  const card = radius === undefined ? null : ({ borderRadius: radius, borderCurve: 'continuous', overflow: 'hidden' } as const);
  return (
    <View
      testID={testID}
      style={card}
      onLayout={(e) => ctl.measure(e.nativeEvent.layout.width)}>
      {leading ? (
        // Pin: the `secondarySoft` / `secondarySoftOn` pair (a proven 4.5:1 pair, §2.1), shown
        // only while the row moves right.
        <Animated.View
          style={[StyleSheet.absoluteFill, styles.behind, { backgroundColor: colors.secondarySoft, opacity: ctl.leadOpacity }]}
          importantForAccessibility="no-hide-descendants"
          accessibilityElementsHidden>
          <Icon name={leading.icon} size={20} color={colors.secondarySoftOn} />
          <Text variant="subheadline" color={colors.secondarySoftOn} style={styles.behindText}>
            {leading.label}
          </Text>
        </Animated.View>
      ) : null}
      {trailing || trailingPrimary ? (
        // Hidden from screen readers: they have the same actions on the row itself.
        <Animated.View
          pointerEvents={open ? 'auto' : 'none'}
          style={[
            StyleSheet.absoluteFill,
            styles.buttons,
            { backgroundColor: trailingPrimary ? colors.secondarySoft : colors.danger, opacity: ctl.trailOpacity },
          ]}
          importantForAccessibility="no-hide-descendants"
          accessibilityElementsHidden>
          {trailingPrimary ? <SwipeButton action={trailingPrimary} onPress={() => void ctl.runTrailing(trailingPrimary)} /> : null}
          {trailing && !full ? <SwipeButton action={trailing} danger onPress={() => void ctl.runTrailing(trailing)} /> : null}
        </Animated.View>
      ) : null}
      <Animated.View
        style={[{ transform: [{ translateX: ctl.offset }] }, card, radius === undefined ? { backgroundColor: colors.surface } : null]}
        {...(swipeable ? ctl.responder.panHandlers : {})}>
        {radius === undefined ? null : (
          // A glass card is see-through: a ground under it while it moves over the buttons.
          <Animated.View pointerEvents="none" style={[StyleSheet.absoluteFill, { backgroundColor: colors.surface, opacity: Animated.add(ctl.leadOpacity, ctl.trailOpacity) }]} />
        )}
        {children(a11y)}
        {open ? <View testID="swipe-close" style={StyleSheet.absoluteFill} onStartShouldSetResponder={() => true} onResponderGrant={ctl.close} /> : null}
      </Animated.View>
    </View>
  );
}

function SwipeButton({ action, danger = false, onPress }: { action: RowAction; danger?: boolean; onPress: () => void }) {
  const { colors } = useDesign();
  const color = danger ? colors.dangerOn : colors.secondarySoftOn;
  return (
    <Pressable testID={`swipe-${action.name}`} onPress={onPress} style={[styles.button, { backgroundColor: danger ? colors.danger : colors.secondarySoft }]}>
      <Icon name={action.icon} size={20} color={color} />
      <Text variant="footnote" color={color} style={styles.behindText} numberOfLines={1} maxFontSizeMultiplier={1.3}>
        {action.label}
      </Text>
    </Pressable>
  );
}

const styles = StyleSheet.create({
  behind: { flexDirection: 'row', alignItems: 'center', justifyContent: 'flex-start', gap: 6, paddingHorizontal: 20 },
  buttons: { flexDirection: 'row', justifyContent: 'flex-end' },
  button: { width: SWIPE_BUTTON_WIDTH, alignItems: 'center', justifyContent: 'center', gap: 4 },
  behindText: { fontWeight: '600' },
});
