/**
 * How a node is drawn (#3972): its colour says its layer, its shape its type
 * family — four colours and seven shapes, not v1's sixty colours that no
 * legend could name. A type the table does not list by name still lands in
 * its family through a word of it, so `api_endpoint` is a service and
 * `DataTable` is data.
 *
 * The layers are the GRAPH'S: the e2e seed's layers (application, domain,
 * infrastructure, documentation) matched none of a fixed code / service /
 * data / product list but `domain`, so three of four drew in the "other"
 * grey (issue 3972 review). The ranking tests below fail on that mapping.
 */
import { describe, expect, it } from 'vitest';

import { LAYER_PALETTE_SIZE, OTHER_FAMILY, SHAPE_FAMILIES, layerIndex, rankLayers, shapeFamily } from './graphEncoding';

/** The e2e seed's layer counts, as `get_stats` reports them. */
const SEEDED_LAYERS = [
  { name: 'application', count: 2 },
  { name: 'domain', count: 1 },
  { name: 'infrastructure', count: 1 },
  { name: 'documentation', count: 2 },
];

describe('rankLayers', () => {
  it('gives every seeded layer a colour of its own, none of them "other"', () => {
    const order = rankLayers(SEEDED_LAYERS, []);
    const indexes = SEEDED_LAYERS.map((layer) => layerIndex(order, layer.name));
    expect(indexes).not.toContain(null);
    expect(new Set(indexes).size).toBe(SEEDED_LAYERS.length);
  });

  it('orders by entity count, most first, ties by name', () => {
    expect(rankLayers(SEEDED_LAYERS, [])).toEqual(['application', 'documentation', 'domain', 'infrastructure']);
  });

  it('merges case and space variants of one layer', () => {
    expect(rankLayers([{ name: ' Code', count: 1 }, { name: 'code', count: 2 }], [])).toEqual(['code']);
  });

  it('appends canvas layers the counts do not name, by name, and skips empty ones', () => {
    expect(rankLayers([{ name: 'code', count: 1 }], ['zeta', 'Alpha', 'code', ''])).toEqual(['code', 'alpha', 'zeta']);
  });

  it('keeps a layer on its colour as the canvas grows: the counts decide, not the canvas', () => {
    const before = rankLayers(SEEDED_LAYERS, ['domain']);
    const after = rankLayers(SEEDED_LAYERS, ['infrastructure', 'domain', 'application']);
    expect(after).toEqual(before);
  });
});

describe('layerIndex', () => {
  const order = ['a', 'b', 'c', 'd', 'e', 'f'];

  it('answers the palette index of the first layers, in any case', () => {
    expect(layerIndex(order, 'a')).toBe(0);
    expect(layerIndex(order, ' D ')).toBe(3);
  });

  it('answers null past the palette, and for a layer it does not know', () => {
    expect(LAYER_PALETTE_SIZE).toBe(4);
    expect(layerIndex(order, 'e')).toBeNull();
    expect(layerIndex(order, 'unknown')).toBeNull();
  });
});

describe('shapeFamily', () => {
  it('matches a listed type exactly', () => {
    expect(shapeFamily('class').shape).toBe('ellipse');
    expect(shapeFamily('module').shape).toBe('round-rectangle');
    expect(shapeFamily('endpoint').shape).toBe('diamond');
    expect(shapeFamily('table').shape).toBe('barrel');
    expect(shapeFamily('feature').shape).toBe('hexagon');
    expect(shapeFamily('document').shape).toBe('tag');
  });

  it('matches a compound type by one of its words', () => {
    expect(shapeFamily('api_endpoint').family).toBe('service');
    expect(shapeFamily('DataTable').family).toBe('data');
    expect(shapeFamily('Python Class').family).toBe('symbol');
  });

  it('puts every other type in the octagon family', () => {
    expect(shapeFamily('widget')).toBe(OTHER_FAMILY);
    expect(shapeFamily('')).toBe(OTHER_FAMILY);
  });

  it('gives each family its own shape, so a shape names one family', () => {
    const shapes = [...SHAPE_FAMILIES, OTHER_FAMILY].map((family) => family.shape);
    expect(new Set(shapes).size).toBe(shapes.length);
  });
});
