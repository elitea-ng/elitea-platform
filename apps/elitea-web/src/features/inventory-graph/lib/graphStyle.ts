/**
 * The canvas stylesheet, from theme tokens (#3972, ADR-0062).
 *
 * CYTOSCAPE CANNOT READ A CSS VARIABLE. It paints on a canvas, and a canvas
 * takes a colour value, not `var(--el-palette-primary-main)`. So every token
 * is RESOLVED: the theme's own `vars` give the variable's name, and
 * `getComputedStyle` on the canvas's element gives its current value — the
 * value the active colour scheme and the active brand pack (ADR-0024
 * runtime branding) put there. The caller re-resolves when the scheme or the
 * theme changes and re-applies the stylesheet, so switching light and dark,
 * or a new brand, re-colours the canvas without a reload.
 *
 * The four layer colours are the brand CHART series, which the theme does not
 * carry as variables: they are read from the token file per scheme.
 */
import type { Theme } from '@mui/material/styles';

import { BRAND_TOKENS } from '@elitea/client-core/brand';

import { LAYER_GROUPS } from './graphEncoding';

/** Every colour the stylesheet uses, resolved to values a canvas can paint. */
export interface GraphTokens {
  readonly layers: readonly string[];
  readonly unknownLayer: string;
  readonly selected: string;
  readonly highlight: string;
  readonly edge: string;
  readonly label: string;
  readonly edgeLabel: string;
  readonly labelBackground: string;
}

/**
 * `var(--name)` or `var(--name, fallback)` split into its parts, or null for
 * any other value. Split by hand, not by a regular expression: a fallback is
 * itself often a `var(…)` or an `rgba(…)`, whose parentheses a pattern that
 * stops at the first `)` cannot see past.
 */
function splitVar(expression: string): { readonly name: string; readonly fallback: string } | null {
  if (!expression.startsWith('var(') || !expression.endsWith(')')) return null;
  const inner = expression.slice(4, -1);
  const comma = inner.indexOf(',');
  const name = (comma === -1 ? inner : inner.slice(0, comma)).trim();
  if (!name.startsWith('--')) return null;
  return { name, fallback: comma === -1 ? '' : inner.slice(comma + 1).trim() };
}

/**
 * The value of a theme expression on `element`: a `var(--name, fallback)`
 * resolved through the computed style, anything else as written.
 */
export function resolveCssValue(expression: string, element: Element): string {
  const parts = splitVar(expression.trim());
  if (parts === null) return expression;
  const value = getComputedStyle(element).getPropertyValue(parts.name).trim();
  if (value !== '') return value;
  return parts.fallback === '' ? '' : resolveCssValue(parts.fallback, element);
}

/** The scheme the document shows: the attribute the theme's selector reads. */
export function activeScheme(attribute: string): 'light' | 'dark' {
  return document.documentElement.getAttribute(attribute) === 'dark' ? 'dark' : 'light';
}

/** Resolve every token for `element` in `scheme`. */
export function readGraphTokens(theme: Theme, element: Element, scheme: 'light' | 'dark'): GraphTokens {
  // Each colour read through its full dotted path: the brand-pack check
  // (theme gate, check 7) finds the variables the tree uses by that path.
  const resolve = (expression: string) => resolveCssValue(expression, element);
  const series = BRAND_TOKENS.chart[scheme];
  return {
    layers: LAYER_GROUPS.map((group) => series[group.slot] ?? ''),
    unknownLayer: resolve(theme.vars.palette.role.textMuted),
    selected: resolve(theme.vars.palette.role.primary),
    highlight: resolve(theme.vars.palette.role.signal),
    edge: resolve(theme.vars.palette.divider),
    label: resolve(theme.vars.palette.role.text),
    edgeLabel: resolve(theme.vars.palette.role.textMuted),
    labelBackground: resolve(theme.vars.palette.role.bg),
  };
}

/** A Cytoscape stylesheet block, as plain data. */
export interface StyleBlock {
  readonly selector: string;
  readonly style: Readonly<Record<string, string | number>>;
}

/**
 * The stylesheet. State styles: `:selected` takes a primary border; a
 * highlighted node (cited by Ask, or newly added) a signal ring; a dimmed one
 * 0.3 opacity. Edge labels show only on edges with the `labelled` class,
 * which the canvas sets at zoom 0.8 and above or on hover.
 */
export function graphStylesheet(tokens: GraphTokens): readonly StyleBlock[] {
  const layerBlocks = tokens.layers.map((colour, slot) => ({
    selector: `node[layerSlot = ${String(slot)}]`,
    style: { 'background-color': colour },
  }));
  return [
    {
      selector: 'node',
      style: {
        'background-color': tokens.unknownLayer,
        shape: 'data(shape)',
        label: 'data(label)',
        color: tokens.label,
        'font-size': 10,
        'text-valign': 'bottom',
        'text-margin-y': 4,
        'text-wrap': 'ellipsis',
        'text-max-width': 120,
        width: 24,
        height: 24,
        'border-width': 1,
        'border-color': tokens.edge,
      },
    },
    ...layerBlocks,
    { selector: 'node:selected', style: { 'border-width': 3, 'border-color': tokens.selected } },
    {
      selector: 'node.highlighted',
      style: { 'underlay-color': tokens.highlight, 'underlay-opacity': 0.45, 'underlay-padding': 6 },
    },
    { selector: '.dimmed', style: { opacity: 0.3 } },
    {
      selector: 'edge',
      style: {
        width: 1,
        'line-color': tokens.edge,
        'target-arrow-color': tokens.edge,
        'target-arrow-shape': 'triangle',
        'curve-style': 'bezier',
        'font-size': 9,
        color: tokens.edgeLabel,
        'text-background-color': tokens.labelBackground,
        'text-background-opacity': 0.7,
        'text-background-padding': 2,
        'text-rotation': 'autorotate',
      },
    },
    { selector: 'edge.labelled', style: { label: 'data(label)' } },
  ];
}
