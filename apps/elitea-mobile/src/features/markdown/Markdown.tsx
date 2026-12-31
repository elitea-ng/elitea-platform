import { memo, useMemo, useState } from 'react';
import { StyleSheet, View } from 'react-native';
import { useMarkdown } from 'react-native-marked';

import { useDesign } from '@/design/DesignProvider';
import { fadeIn, nextBirths, textLength, type Birth } from '@/features/markdown/fade';
import { closeOpenMarks, splitBlocks } from '@/features/markdown/growingText';
import { MONOSPACE_FONT } from '@/features/markdown/monospace';
import { SafeRenderer, type SafeRendererOptions } from '@/features/markdown/SafeRenderer';
import { SmoothHeight } from '@/features/markdown/SmoothHeight';
import { withStableKeys } from '@/features/markdown/stableKeys';
import { useSmoothText } from '@/features/markdown/useSmoothText';
import { useShareOut } from '@/security/policy';
import { useTextSelectable } from '@/security/textSelection';
import type { LinkOpener } from '@/features/markdown/links';
import { ramp } from '@/ui';

export interface MarkdownProps {
  value: string;
  /** The answer still grows: its words fade in one after another and its height follows smoothly. */
  streaming?: boolean;
  openLink?: LinkOpener;
  /** In-app links (the wiki reader's citations): see `SafeRendererOptions.internalLink`. */
  internalLink?: SafeRendererOptions['internalLink'];
  /** Draws a `mermaid` block (the wiki reader). */
  renderDiagram?: SafeRendererOptions['renderDiagram'];
}

export { MONOSPACE_FONT };

/** Agent output as markdown, through the SafeRenderer (no remote images, guarded links). */
export function Markdown({ value, streaming = false, ...options }: MarkdownProps) {
  const drawing = useDrawing(options);
  // Once growing, always growing: the last words of a finished answer still fade in.
  const [grows, setGrows] = useState(streaming);
  if (streaming && !grows) setGrows(true);
  return grows ? <GrowingMarkdown value={value} streaming={streaming} drawing={drawing} /> : <StillMarkdown value={value} drawing={drawing} />;
}

type Drawing = NonNullable<Parameters<typeof useMarkdown>[1]>;

/** How the blocks are drawn: the safe renderer and the design's styles. */
function useDrawing({ openLink, internalLink, renderDiagram }: Omit<MarkdownProps, 'value' | 'streaming'>): Drawing {
  const { colors, scheme } = useDesign();
  const copyable = useShareOut();
  const selectable = useTextSelectable();
  const renderer = useMemo(
    () => new SafeRenderer({ openLink, chipStyle: { ...ramp.subheadline, color: colors.accent }, selectable, copyable, internalLink, renderDiagram }),
    [openLink, colors.accent, selectable, copyable, internalLink, renderDiagram],
  );
  // The type ramp, not the library's sizes: body text is the body role (17 pt on iOS), headings
  // step down the title roles, and every size scales with Dynamic Type / font scale.
  const markedStyles = useMemo(
    () => ({
      text: { ...ramp.body, color: colors.bubbleAgentText },
      paragraph: { paddingVertical: 2 },
      strong: { fontWeight: '600' as const },
      h1: { ...ramp.title2, fontWeight: '700' as const, color: colors.bubbleAgentText },
      h2: { ...ramp.title3, fontWeight: '600' as const, color: colors.bubbleAgentText },
      h3: { ...ramp.headline, fontWeight: '600' as const, color: colors.bubbleAgentText },
      h4: { ...ramp.headline, fontWeight: '600' as const, color: colors.bubbleAgentText },
      li: { ...ramp.body, color: colors.bubbleAgentText },
      link: { ...ramp.body, color: colors.accent, textDecorationLine: 'underline' as const },
      blockquote: { borderStartWidth: 3, borderStartColor: colors.separatorStrong, paddingStart: 10 },
      // react-native-marked styles inline code italic and light in the body face; code reads as
      // code only in an upright monospace face, on the sunken tone.
      codespan: { fontFamily: MONOSPACE_FONT, fontStyle: 'normal' as const, fontWeight: '400' as const, backgroundColor: colors.surfaceSunken },
      codeText: { fontFamily: MONOSPACE_FONT, fontStyle: 'normal' as const },
      hr: { backgroundColor: colors.separator },
    }),
    [colors],
  );
  return useMemo(
    () => ({
      renderer,
      styles: markedStyles,
      colorScheme: scheme,
      theme: {
        colors: { text: colors.bubbleAgentText, link: colors.accent, border: colors.separator, code: colors.surfaceSunken },
      },
    }),
    [renderer, markedStyles, scheme, colors],
  );
}

function StillMarkdown({ value, drawing }: { value: string; drawing: Drawing }) {
  const nodes = useMarkdown(value, drawing);
  const stable = useMemo(() => withStableKeys(nodes), [nodes]);
  return <View style={styles.container}>{stable}</View>;
}

/** Words can still fade in this many of the last blocks (a short heading, then a paragraph). */
const YOUNG_BLOCKS = 3;

function GrowingMarkdown({ value, streaming, drawing }: { value: string; streaming: boolean; drawing: Drawing }) {
  const { reduceMotion } = useDesign();
  const { text, now } = useSmoothText(value, { streaming, gradual: !reduceMotion });
  const whole = !streaming && text.trimEnd() === value.trimEnd();
  const blocks = useMemo(() => splitBlocks(whole ? text : closeOpenMarks(text)), [text, whole]);
  const content = (
    <View style={styles.container}>
      {blocks.map((source, index) => (
        <GrowingBlock key={index} source={source} now={index >= blocks.length - YOUNG_BLOCKS ? now : Infinity} drawing={drawing} />
      ))}
    </View>
  );
  return reduceMotion ? content : <SmoothHeight>{content}</SmoothHeight>;
}

/** One block of a growing answer. A finished block keeps its props, so only the end is worked on. */
const GrowingBlock = memo(function GrowingBlock({ source, now, drawing }: { source: string; now: number; drawing: Drawing }) {
  const nodes = useMarkdown(source, drawing);
  const stable = useMemo(() => withStableKeys(nodes), [nodes]);
  const length = useMemo(() => textLength(stable), [stable]);
  const [births, setBirths] = useState<Birth[]>([]);
  if (length !== (births.at(-1)?.to ?? 0)) setBirths(nextBirths(births, length, now));
  return <>{fadeIn(stable, births, now)}</>;
});

const styles = StyleSheet.create({
  container: { gap: 4 },
});
