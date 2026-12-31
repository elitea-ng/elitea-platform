import { cloneElement, isValidElement, type ReactNode } from 'react';
import { StyleSheet, Text, type TextStyle } from 'react-native';

import { FADE_MS } from '@/features/markdown/useSmoothText';
import { formatColor, parseColor } from '@/theme/color';

/** Characters `from`–`to` of a block's visible text, and when they came on screen. */
export interface Birth {
  from: number;
  to: number;
  at: number;
}

/** The births after the block's text became `length` characters long at `now`. */
export function nextBirths(births: readonly Birth[], length: number, now: number): Birth[] {
  const at = Number.isFinite(now) ? now : 0;
  const shown = births.at(-1)?.to ?? 0;
  const kept = births.map((b) => ({ ...b, to: Math.min(b.to, length) })).filter((b) => b.from < b.to && at - b.at <= FADE_MS);
  return length > shown ? [...kept, { from: shown, to: length, at }] : kept.length > 0 ? kept : [{ from: 0, to: length, at: 0 }];
}

/** How far a character that came at `at` has faded in: 0 to 1, fast first. */
function opacityAt(at: number, now: number): number {
  const t = Math.min(Math.max((now - at) / FADE_MS, 0), 1);
  return 1 - (1 - t) * (1 - t);
}

function faded(color: unknown, opacity: number): string | undefined {
  const rgba = parseColor(color);
  return rgba === null ? undefined : formatColor({ ...rgba, a: rgba.a * opacity });
}

const NODE_PROPS = ['children', 'li', 'header', 'rows'] as const;

/** Walks a block's nodes in reading order, counting visible characters; with births it draws the young ones faded. */
class Walk {
  at = 0;
  constructor(
    private readonly births: readonly Birth[],
    private readonly now: number,
  ) {}

  text(value: string, color: unknown): ReactNode {
    const start = this.at;
    this.at += value.length;
    const young = this.births.filter((b) => b.to > start && b.from < this.at && this.now - b.at < FADE_MS);
    if (young.length === 0) return value;
    const parts: ReactNode[] = [];
    let done = 0;
    for (const b of young) {
      const from = Math.max(b.from - start, done);
      const to = Math.min(b.to - start, value.length);
      if (from > done) parts.push(value.slice(done, from));
      parts.push(
        <Text key={`fade-${b.from}`} style={{ color: faded(color, opacityAt(b.at, this.now)) }}>
          {value.slice(from, to)}
        </Text>,
      );
      done = to;
    }
    if (done < value.length) parts.push(value.slice(done));
    return parts;
  }

  node(node: ReactNode, color: unknown): ReactNode {
    if (typeof node === 'string') return this.text(node, color);
    if (Array.isArray(node)) return node.map((child: ReactNode) => this.node(child, color));
    if (!isValidElement<Record<string, unknown>>(node)) return node;
    const style = StyleSheet.flatten(node.props.style as TextStyle | undefined);
    const props: Record<string, unknown> = {};
    const own = style?.color ?? color;
    // The ground of inline code comes with its first word, not before it.
    const ground = style?.backgroundColor;
    const birth = ground === undefined ? undefined : this.births.find((b) => b.from <= this.at && this.at < b.to);
    if (birth && this.now - birth.at < FADE_MS) props.style = [style, { backgroundColor: faded(ground, opacityAt(birth.at, this.now)) }];
    if (typeof node.props.code === 'string') {
      const start = this.at;
      this.at += node.props.code.length;
      const { births, now } = this;
      if (births.some((b) => b.to > start && now - b.at < FADE_MS)) {
        props.draw = (code: string, codeColor: unknown) => {
          const inside = new Walk(births, now);
          inside.at = start;
          return inside.text(code, codeColor);
        };
      }
    }
    for (const name of NODE_PROPS) if (node.props[name] !== undefined) props[name] = this.node(node.props[name] as ReactNode, own);
    return cloneElement(node, props);
  }
}

/** The number of visible characters in `nodes`. */
export function textLength(nodes: readonly ReactNode[]): number {
  const walk = new Walk([], Infinity);
  walk.node(nodes as ReactNode[], undefined);
  return walk.at;
}

/** `nodes` with the characters that came a moment ago still fading in. */
export function fadeIn(nodes: ReactNode[], births: readonly Birth[], now: number): ReactNode {
  if (!births.some((b) => now - b.at < FADE_MS)) return nodes;
  return new Walk(births, now).node(nodes, undefined);
}
