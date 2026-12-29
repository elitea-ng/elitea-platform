/**
 * The readable-colour floor (ADR-0062 Amendment 3): WCAG contrast and
 * `floorContrast`, which moves a colour the least that makes it readable.
 *
 * It sits beside `color.ts` (the derivation) rather than in it, because the
 * two together are over the file-size limit; it reads the parsers and
 * `formatHex` from there, so a colour means the same thing in both.
 */
import type { Rgba } from './color';
import { clamp, formatHex, parseColor } from './color';

/** WCAG relative luminance of an OPAQUE colour, 0 (black) to 1 (white). */
export function relativeLuminance({ r, g, b }: Rgba): number {
  const linear = (value: number): number => {
    const c = value / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * linear(r) + 0.7152 * linear(g) + 0.0722 * linear(b);
}

/** `foreground` composited over an opaque `background` (source-over). */
export function compositeOver(foreground: Rgba, background: Rgba): Rgba {
  const a = foreground.a;
  return {
    r: foreground.r * a + background.r * (1 - a),
    g: foreground.g * a + background.g * (1 - a),
    b: foreground.b * a + background.b * (1 - a),
    a: 1,
  };
}

/**
 * The colour `overlay` (a translucent wash, such as a hover fill) shows over
 * `base`, as `#rrggbb`. A value that cannot be parsed gives `base` back.
 */
export function washOver(overlay: string, base: string): string {
  const top = parseColor(overlay);
  const ground = parseColor(base);
  if (top === null || ground === null) return base;
  return formatHex(compositeOver(top, { ...ground, a: 1 }));
}

function contrastOf(foreground: Rgba, background: Rgba): number {
  const l1 = relativeLuminance(foreground);
  const l2 = relativeLuminance(background);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

/**
 * The first of `candidates` that reads `min`:1 on `fill`, else the one that
 * reads best. A candidate or a fill this cannot parse is skipped; with no
 * candidate left the first one comes back as it was.
 */
export function readableOn(fill: string, candidates: readonly string[], min: number): string {
  const ground = parseColor(fill);
  const parsed = candidates.flatMap((candidate) => {
    const colour = parseColor(candidate);
    return ground === null || colour === null ? [] : [{ candidate, ratio: contrastOf(colour, { ...ground, a: 1 }) }];
  });
  const passing = parsed.find(({ ratio }) => ratio >= min);
  if (passing !== undefined) return passing.candidate;
  const best = parsed.reduce<(typeof parsed)[number] | undefined>((a, b) => (a === undefined || b.ratio > a.ratio ? b : a), undefined);
  return best?.candidate ?? candidates[0] ?? fill;
}

/** Which way a colour moves to gain contrast: toward white or toward black. */
export type ContrastDirection = 'lighter' | 'darker';

const toLinear = (value: number): number => {
  const c = value / 255;
  return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
};
const toGamma = (value: number): number =>
  255 * (value <= 0.0031308 ? value * 12.92 : 1.055 * value ** (1 / 2.4) - 0.055);

interface Oklch {
  l: number;
  c: number;
  h: number;
}

/** sRGB to OKLCH (Ottosson's OKLab), hue in radians. */
function toOklch({ r, g, b }: Rgba): Oklch {
  const [lr, lg, lb] = [toLinear(r), toLinear(g), toLinear(b)];
  const l = Math.cbrt(0.4122214708 * lr + 0.5363325363 * lg + 0.0514459929 * lb);
  const m = Math.cbrt(0.2119034982 * lr + 0.6806995451 * lg + 0.1073969566 * lb);
  const s = Math.cbrt(0.0883024619 * lr + 0.2817188376 * lg + 0.6299787005 * lb);
  const a = 1.9779984951 * l - 2.428592205 * m + 0.4505937099 * s;
  const bb = 0.0259040371 * l + 0.7827717662 * m - 0.808675766 * s;
  return {
    l: 0.2104542553 * l + 0.793617785 * m - 0.0040720468 * s,
    c: Math.hypot(a, bb),
    h: Math.atan2(bb, a),
  };
}

/** OKLCH to linear sRGB channels (possibly outside 0..1). */
function oklchToLinear({ l, c, h }: Oklch): [number, number, number] {
  const a = c * Math.cos(h);
  const b = c * Math.sin(h);
  const lc = (l + 0.3963377774 * a + 0.2158037573 * b) ** 3;
  const mc = (l - 0.1055613458 * a - 0.0638541728 * b) ** 3;
  const sc = (l - 0.0894841775 * a - 1.291485548 * b) ** 3;
  return [
    4.0767416621 * lc - 3.3077115913 * mc + 0.2309699292 * sc,
    -1.2684380046 * lc + 2.6097574011 * mc - 0.3413193965 * sc,
    -0.0041960863 * lc - 0.7034186147 * mc + 1.707614701 * sc,
  ];
}

const inGamut = (channels: readonly number[]): boolean => channels.every((v) => v >= -1e-4 && v <= 1 + 1e-4);

/**
 * The colour at OKLCH lightness `l` with the hue of `from`, as an opaque
 * colour rounded to the 8-bit channels a hex string holds. Its chroma is the
 * original's, reduced only as far as it takes to stay inside sRGB.
 */
function atLightness(from: Oklch, l: number): Rgba {
  if (l <= 0) return { r: 0, g: 0, b: 0, a: 1 };
  if (l >= 1) return { r: 255, g: 255, b: 255, a: 1 };
  let chroma = from.c;
  if (!inGamut(oklchToLinear({ l, c: chroma, h: from.h }))) {
    let [low, high] = [0, chroma];
    for (let i = 0; i < 24; i++) {
      const mid = (low + high) / 2;
      if (inGamut(oklchToLinear({ l, c: mid, h: from.h }))) low = mid;
      else high = mid;
    }
    chroma = low;
  }
  const [r, g, b] = oklchToLinear({ l, c: chroma, h: from.h }).map((v) =>
    clamp(Math.round(toGamma(clamp(v, 0, 1))), 0, 255),
  );
  return { r: r as number, g: g as number, b: b as number, a: 1 };
}

/**
 * The least change to `color` that gives it `min`:1 contrast on every one of
 * `surfaces` (WCAG 2.x, `#rrggbb` strings; a translucent wash is passed as
 * its composite, see `washOver`).
 *
 *  - A colour that already passes comes back as the SAME STRING, so applying
 *    this to a pack's values is the identity wherever the pack is readable.
 *  - Otherwise only the OKLCH lightness moves, toward white (`lighter`) or
 *    black (`darker`), by the smallest amount that passes. Hue is kept to a
 *    fraction of a degree (HSL lightness drifts it by 6 degrees or more).
 *    Chroma is kept too, reduced only to stay inside sRGB.
 *  - Candidates are rounded to hex inside the search, so the returned
 *    colour's ratio is the one that is measured, never a rounding below
 *    `min`. The asked direction is tried first, then the other (a tuned
 *    surface can sit on the far side of the colour). If neither white nor
 *    black reaches `min` on these surfaces, the colour comes back as it was:
 *    an extreme that also fails is never better than the original.
 *  - A colour or surface this cannot parse, and a translucent colour, come
 *    back unchanged.
 *
 * No dependency: about 60 lines of OKLab arithmetic.
 */
export function floorContrast(
  color: string,
  surfaces: readonly string[],
  min: number,
  direction: ContrastDirection,
): string {
  const source = parseColor(color);
  const grounds = surfaces.map(parseColor);
  if (source === null || source.a < 1 || grounds.length === 0 || grounds.some((g) => g === null)) return color;
  const opaque = grounds.map((g) => ({ ...(g as Rgba), a: 1 }));
  const worst = (candidate: Rgba): number => Math.min(...opaque.map((g) => contrastOf(candidate, g)));
  if (worst(source) >= min) return color;
  const origin = toOklch(source);
  // A tuned surface can sit on the far side of the colour (a dark `bg` in the
  // light scheme): then the asked direction cannot reach `min`, and the other
  // one is tried. If neither can, the colour is returned as it was: an
  // extreme that also fails is never better than the original.
  const reach = (way: ContrastDirection): boolean => worst(atLightness(origin, way === 'lighter' ? 1 : 0)) >= min;
  const way = [direction, direction === 'lighter' ? 'darker' : 'lighter'].find((d) => reach(d as ContrastDirection)) as
    | ContrastDirection
    | undefined;
  if (way === undefined) return color;
  let [failing, passing] = [origin.l, way === 'lighter' ? 1 : 0];
  for (let i = 0; i < 32; i++) {
    const mid = (failing + passing) / 2;
    if (worst(atLightness(origin, mid)) >= min) passing = mid;
    else failing = mid;
  }
  return formatHex(atLightness(origin, passing));
}
