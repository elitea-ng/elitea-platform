import type { ReactNode } from 'react';
import { StyleSheet, View } from 'react-native';
import Animated, { Easing, useAnimatedStyle, useSharedValue, withTiming } from 'react-native-reanimated';

const GROW_MS = 260;

/** Its height follows its content smoothly: a new line slides the text above it up, it does not jump. */
export function SmoothHeight({ children }: { children: ReactNode }) {
  const height = useSharedValue(-1);
  const style = useAnimatedStyle(() => (height.get() < 0 ? {} : { height: height.get() }));
  return (
    <Animated.View style={[styles.clip, style]}>
      <View
        style={styles.content}
        onLayout={(event) => {
          const next = event.nativeEvent.layout.height;
          height.set(height.get() < 0 ? next : withTiming(next, { duration: GROW_MS, easing: Easing.out(Easing.cubic) }));
        }}>
        {children}
      </View>
    </Animated.View>
  );
}

const styles = StyleSheet.create({
  clip: { overflow: 'hidden' },
  // Out of the flow: inside it the content could never be measured higher than the frame is now.
  content: { position: 'absolute', top: 0, start: 0, end: 0 },
});
