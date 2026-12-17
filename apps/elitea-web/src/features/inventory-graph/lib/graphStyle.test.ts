/**
 * Node colours come from the theme (#3972), resolved to values a canvas can
 * paint: the four layer colours are a categorical set from the brand's chart
 * series and the success and warning roles for the active scheme, and every other colour
 * is a theme CSS variable read off the canvas element — so a brand or scheme
 * change repaints the graph, and no colour is written in this feature.
 *
 * The set is CHECKED, in both schemes: every colour stands out from the
 * canvas (3:1, WCAG 1.4.11) and from every other layer colour, and "other"
 * is hollow so it cannot equal a layer. No layer is the muted grey the shape
 * legend and the "other" outline are drawn in. The old set (chart series 1-4)
 * fails: violet is indigo's near twin, and slate IS that grey in the dark
 * scheme (the e2e graph baseline showed the infrastructure layer in it).
 */
import { afterEach, describe, expect, it, vi } from 'vitest';

import { BRAND_TOKENS } from '@elitea/client-core/brand';
import { DEFAULT_BRAND_PACK, buildEliteaTheme } from '@/shared/brand';

import { rankLayers } from './graphEncoding';
import {
  activeScheme,
  graphStylesheet,
  layerPaint,
  layerPalette,
  readGraphTokens,
  resolveCssValue,
  type GraphTokens,
} from './graphStyle';

/** Linear-light channel of an sRGB byte. */
function channel(byte: number): number {
  const value = byte / 255;
  return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
}

function bytes(hex: string): readonly [number, number, number] {
  const digits = hex.replace('#', '');
  return [0, 2, 4].map((at) => Number.parseInt(digits.slice(at, at + 2), 16)) as unknown as [number, number, number];
}

function luminance(hex: string): number {
  const [r, g, b] = bytes(hex).map(channel) as unknown as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(one: string, two: string): number {
  const [low, high] = [luminance(one), luminance(two)].sort((a, b) => a - b) as [number, number];
  return (high + 0.05) / (low + 0.05);
}

/** CIE L*a*b* of an sRGB colour (D65). */
function lab(hex: string): readonly [number, number, number] {
  const [r, g, b] = bytes(hex).map(channel) as unknown as [number, number, number];
  const x = (0.4124 * r + 0.3576 * g + 0.1805 * b) / 0.95047;
  const y = 0.2126 * r + 0.7152 * g + 0.0722 * b;
  const z = (0.0193 * r + 0.1192 * g + 0.9505 * b) / 1.08883;
  const f = (t: number) => (t > 0.008856 ? Math.cbrt(t) : 7.787 * t + 16 / 116);
  return [116 * f(y) - 16, 500 * (f(x) - f(y)), 200 * (f(y) - f(z))];
}

/** Colour distance (CIE76 ΔE): about 20 and up reads as two categories at node size. */
function distance(one: string, two: string): number {
  const [l1, a1, b1] = lab(one);
  const [l2, a2, b2] = lab(two);
  return Math.hypot(l1 - l2, a1 - a2, b1 - b2);
}

const MIN_CONTRAST = 3;
const MIN_DISTANCE = 20;
const SCHEMES = ['light', 'dark'] as const;

afterEach(() => {
  vi.restoreAllMocks();
  document.documentElement.removeAttribute('data-test-scheme');
});

/** A computed style that answers `values` and '' for any other variable. */
function stubComputedStyle(values: Readonly<Record<string, string>>): void {
  vi.spyOn(window, 'getComputedStyle').mockReturnValue({
    getPropertyValue: (name: string) => values[name] ?? '',
  } as CSSStyleDeclaration);
}

describe('resolveCssValue', () => {
  it('reads a variable off the element', () => {
    stubComputedStyle({ '--el-palette-divider': ' resolved-divider ' });
    expect(resolveCssValue('var(--el-palette-divider)', document.body)).toBe('resolved-divider');
  });

  it('falls back through a nested var when the first is unset', () => {
    stubComputedStyle({ '--b': 'second-value' });
    expect(resolveCssValue('var(--a, var(--b))', document.body)).toBe('second-value');
  });

  it('falls back to a value whose own parentheses hold commas, as a colour function does', () => {
    stubComputedStyle({});
    expect(resolveCssValue('var(--unset, mix(one, two, three))', document.body)).toBe('mix(one, two, three)');
  });

  it('passes a plain value through', () => {
    expect(resolveCssValue('plain-value', document.body)).toBe('plain-value');
  });
});

describe('activeScheme', () => {
  it('reads the scheme attribute, light unless it says dark', () => {
    expect(activeScheme('data-test-scheme')).toBe('light');
    document.documentElement.setAttribute('data-test-scheme', 'dark');
    expect(activeScheme('data-test-scheme')).toBe('dark');
  });
});

describe('readGraphTokens', () => {
  const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

  it('takes the layer colours from the scheme shown, the success role resolved off the element', () => {
    stubComputedStyle({ '--el-palette-role-success': 'resolved-success', '--el-palette-role-warning': 'resolved-warning' });
    const light = readGraphTokens(theme, document.body, 'light');
    const dark = readGraphTokens(theme, document.body, 'dark');
    expect(light.layers).toEqual(layerPalette('light', 'resolved-success', 'resolved-warning'));
    expect(dark.layers).toEqual(layerPalette('dark', 'resolved-success', 'resolved-warning'));
    expect(light.layers).not.toEqual(dark.layers);
    expect(light.layers).toHaveLength(4);
  });

  it('resolves every other colour from a theme variable', () => {
    const getPropertyValue = vi.fn().mockReturnValue('resolved');
    vi.spyOn(window, 'getComputedStyle').mockReturnValue({ getPropertyValue } as unknown as CSSStyleDeclaration);
    const tokens = readGraphTokens(theme, document.body, 'light');
    expect(tokens.selected).toBe('resolved');
    expect(tokens.edge).toBe('resolved');
    for (const [name] of getPropertyValue.mock.calls as [string][]) expect(name).toMatch(/^--[a-z]+-palette-/);
  });
});

describe('layerPalette', () => {
  for (const scheme of SCHEMES) {
    const roles = BRAND_TOKENS.schemes[scheme];
    const palette = layerPalette(scheme, roles.success, roles.warning);

    it(`keeps every ${scheme} layer colour apart from the muted grey of "other" and the shape legend`, () => {
      for (const colour of palette) expect(distance(colour, roles.textMuted)).toBeGreaterThanOrEqual(MIN_DISTANCE);
    });

    it(`stands out from the ${scheme} canvas`, () => {
      for (const colour of palette) expect(contrast(colour, roles.bg)).toBeGreaterThanOrEqual(MIN_CONTRAST);
    });

    it(`keeps every ${scheme} layer colour apart from every other`, () => {
      for (const [index, colour] of palette.entries()) {
        for (const other of palette.slice(index + 1)) expect(distance(colour, other)).toBeGreaterThanOrEqual(MIN_DISTANCE);
      }
    });

    it(`would have failed with the chart series alone in ${scheme} (the set this replaced)`, () => {
      const series = BRAND_TOKENS.chart[scheme];
      const [indigo = '', , violet = '', slate = ''] = series;
      expect(distance(indigo, violet)).toBeLessThan(MIN_DISTANCE);
      if (scheme === 'dark') expect(slate).toBe(roles.textMuted);
    });
  }
});

describe('layerPaint', () => {
  const tokens = { layers: ['c0', 'c1'], otherFill: 'bg', otherOutline: 'muted' } as unknown as GraphTokens;

  it('fills a ranked layer with its colour, and draws "other" hollow', () => {
    expect(layerPaint(tokens, 1)).toEqual({ fill: 'c1', outline: null });
    expect(layerPaint(tokens, null)).toEqual({ fill: 'bg', outline: 'muted' });
  });
});

describe('graphStylesheet', () => {
  const tokens: GraphTokens = {
    layers: ['c0', 'c1', 'c2', 'c3'],
    otherFill: 'canvas',
    otherOutline: 'muted',
    selected: 'primary',
    highlight: 'signal',
    edge: 'divider',
    label: 'text',
    edgeLabel: 'text2',
    labelBackground: 'bg',
  };
  const order = rankLayers(
    [
      { name: 'application', count: 2 },
      { name: 'domain', count: 1 },
      { name: 'infrastructure', count: 1 },
      { name: 'documentation', count: 2 },
      { name: 'say "hi"', count: 0 },
    ],
    [],
  );
  const sheet = graphStylesheet(tokens, order);
  const block = (selector: string) => sheet.find((entry) => entry.selector === selector)?.style;

  it('colours each seeded layer with its own colour, by the layer the node carries', () => {
    expect(block('node[layer = "application"]')?.['background-color']).toBe('c0');
    expect(block('node[layer = "documentation"]')?.['background-color']).toBe('c1');
    expect(block('node[layer = "domain"]')?.['background-color']).toBe('c2');
    expect(block('node[layer = "infrastructure"]')?.['background-color']).toBe('c3');
  });

  it('draws any other layer hollow, in a dashed muted outline, and names no block for it', () => {
    expect(block('node')).toMatchObject({ 'background-color': 'canvas', 'border-color': 'muted', 'border-style': 'dashed' });
    expect(sheet.filter((entry) => entry.selector.startsWith('node[layer'))).toHaveLength(4);
  });

  it('escapes a layer name that holds a quote', () => {
    const quoted = graphStylesheet(tokens, ['say "hi"']);
    expect(quoted.some((entry) => entry.selector === 'node[layer = "say \\"hi\\""]')).toBe(true);
  });

  it('shapes a node by its data, so the shape is the type family', () => {
    expect(block('node')?.['shape']).toBe('data(shape)');
  });

  it('marks the selection, the ring and the dimmed rest', () => {
    expect(block('node:selected')?.['border-color']).toBe('primary');
    expect(block('node:selected')?.['border-style']).toBe('solid');
    expect(block('node.highlighted')?.['underlay-color']).toBe('signal');
    expect(block('.dimmed')?.['opacity']).toBe(0.3);
  });

  it('shows an edge label only on a labelled edge', () => {
    expect(block('edge')).not.toHaveProperty('label');
    expect(block('edge.labelled')?.['label']).toBe('data(label)');
  });
});
