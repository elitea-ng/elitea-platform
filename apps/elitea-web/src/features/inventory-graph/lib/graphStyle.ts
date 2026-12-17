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
 * THE LAYER COLOURS are theme roles, never the token file, so a rebranded
 * build paints its own: the first four DISTINCT values of primary, signal,
 * success, warning and danger, as the active scheme resolves them. In the
 * default brand that is indigo, cyan, green and amber in the dark scheme,
 * and indigo, green, amber and red in the light one (where signal IS
 * primary). graphStyle.test checks the default brand's picks in both schemes
 * for contrast against the canvas, distance from each other and distance
 * from the muted grey the shape legend and the "other" outline use.
 *
 * "OTHER" IS HOLLOW: the canvas colour with a dashed muted outline, so it
 * cannot be read as one of the layers.
 */
import type { Theme } from '@mui/material/styles';

import { LAYER_PALETTE_SIZE } from './graphEncoding';

/** Every colour the stylesheet uses, resolved to values a canvas can paint. */
export interface GraphTokens {
  /** The categorical set, `LAYER_PALETTE_SIZE` colours, in layer order. */
  readonly layers: readonly string[];
  /** "Other": the fill (the canvas colour) and its dashed outline. */
  readonly otherFill: string;
  readonly otherOutline: string;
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

/**
 * The layer colours: the first `LAYER_PALETTE_SIZE` distinct, non-empty
 * values among `candidates`, in order. A brand whose scheme gives two roles
 * one colour (the default light scheme's signal is its primary) moves on to
 * the next role instead of painting two layers alike.
 */
export function layerPalette(candidates: readonly string[]): readonly string[] {
  const picked: string[] = [];
  for (const colour of candidates) {
    const value = colour.trim();
    if (value !== '' && !picked.some((other) => other.toLowerCase() === value.toLowerCase())) picked.push(value);
    if (picked.length === LAYER_PALETTE_SIZE) break;
  }
  return picked;
}

/** Resolve every token for `element`, in the colour scheme it shows. */
export function readGraphTokens(theme: Theme, element: Element): GraphTokens {
  // Each colour read through its full dotted path: the brand-pack check
  // (theme gate, check 7) finds the variables the tree uses by that path.
  const resolve = (expression: string) => resolveCssValue(expression, element);
  return {
    layers: layerPalette([
      resolve(theme.vars.palette.role.primary),
      resolve(theme.vars.palette.role.signal),
      resolve(theme.vars.palette.role.success),
      resolve(theme.vars.palette.role.warning),
      resolve(theme.vars.palette.role.danger),
    ]),
    otherFill: resolve(theme.vars.palette.role.bg),
    otherOutline: resolve(theme.vars.palette.role.textMuted),
    // The text colour, not primary: primary is the first layer's fill, and a
    // ring in a node's own colour would not show.
    selected: resolve(theme.vars.palette.role.text),
    highlight: resolve(theme.vars.palette.role.signal),
    edge: resolve(theme.vars.palette.divider),
    label: resolve(theme.vars.palette.role.text),
    edgeLabel: resolve(theme.vars.palette.role.textMuted),
    labelBackground: resolve(theme.vars.palette.role.bg),
  };
}

/** How one layer is painted: a fill, or hollow with an outline for "other". */
export interface LayerPaint {
  readonly fill: string;
  readonly outline: string | null;
}

/** The paint of the layer at `index` in the colour order (`layerIndex`; null is "other"). */
export function layerPaint(tokens: GraphTokens, index: number | null): LayerPaint {
  const fill = index === null ? undefined : tokens.layers[index];
  return fill === undefined ? { fill: tokens.otherFill, outline: tokens.otherOutline } : { fill, outline: null };
}

/** A string as a Cytoscape selector value: quoted, with its quotes and backslashes escaped. */
function selectorValue(value: string): string {
  return `"${value.replace(/[\\"]/g, (match) => `\\${match}`)}"`;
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
export function graphStylesheet(tokens: GraphTokens, order: readonly string[]): readonly StyleBlock[] {
  const layerBlocks = order.slice(0, LAYER_PALETTE_SIZE).flatMap((layer, index) => {
    const colour = tokens.layers[index];
    return colour === undefined
      ? []
      : [{ selector: `node[layer = ${selectorValue(layer)}]`, style: { 'background-color': colour, 'border-style': 'solid', 'border-color': tokens.edge } }];
  });
  return [
    {
      selector: 'node',
      style: {
        // "Other" unless a layer block below names the node's layer.
        'background-color': tokens.otherFill,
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
        'border-width': 1.5,
        'border-style': 'dashed',
        'border-color': tokens.otherOutline,
      },
    },
    ...layerBlocks,
    { selector: 'node:selected', style: { 'border-width': 3, 'border-style': 'solid', 'border-color': tokens.selected } },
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
