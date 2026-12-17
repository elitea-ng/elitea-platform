/**
 * Node colours come from the theme (#3972), resolved to values a canvas can
 * paint: the four layer colours are the brand's chart series for the active
 * scheme, and every other colour is a theme CSS variable read off the canvas
 * element — so a brand or scheme change repaints the graph, and no colour is
 * written in this feature.
 */
import { afterEach, describe, expect, it, vi } from 'vitest';

import { BRAND_TOKENS } from '@elitea/client-core/brand';
import { DEFAULT_BRAND_PACK, buildEliteaTheme } from '@/shared/brand';

import { activeScheme, graphStylesheet, readGraphTokens, resolveCssValue, type GraphTokens } from './graphStyle';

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

  it('takes the layer colours from the chart series of the scheme shown', () => {
    stubComputedStyle({});
    const light = readGraphTokens(theme, document.body, 'light');
    const dark = readGraphTokens(theme, document.body, 'dark');
    expect(light.layers).toEqual(BRAND_TOKENS.chart.light.slice(0, 4));
    expect(dark.layers).toEqual(BRAND_TOKENS.chart.dark.slice(0, 4));
    expect(light.layers).not.toEqual(dark.layers);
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

describe('graphStylesheet', () => {
  const tokens: GraphTokens = {
    layers: ['c0', 'c1', 'c2', 'c3'],
    unknownLayer: 'muted',
    selected: 'primary',
    highlight: 'signal',
    edge: 'divider',
    label: 'text',
    edgeLabel: 'text2',
    labelBackground: 'bg',
  };
  const sheet = graphStylesheet(tokens);
  const block = (selector: string) => sheet.find((entry) => entry.selector === selector)?.style;

  it('colours a node by its layer slot, muted outside the four', () => {
    expect(block('node')?.['background-color']).toBe('muted');
    expect(block('node[layerSlot = 2]')?.['background-color']).toBe('c2');
  });

  it('shapes a node by its data, so the shape is the type family', () => {
    expect(block('node')?.['shape']).toBe('data(shape)');
  });

  it('marks the selection, the ring and the dimmed rest', () => {
    expect(block('node:selected')?.['border-color']).toBe('primary');
    expect(block('node.highlighted')?.['underlay-color']).toBe('signal');
    expect(block('.dimmed')?.['opacity']).toBe(0.3);
  });

  it('shows an edge label only on a labelled edge', () => {
    expect(block('edge')).not.toHaveProperty('label');
    expect(block('edge.labelled')?.['label']).toBe('data(label)');
  });
});
