/**
 * How a node is drawn (#3972): its colour says its layer, its shape its type
 * family — four colours and seven shapes, not v1's sixty colours that no
 * legend could name. A type the table does not list by name still lands in
 * its family through a word of it, so `api_endpoint` is a service and
 * `DataTable` is data.
 */
import { describe, expect, it } from 'vitest';

import { LAYER_GROUPS, OTHER_FAMILY, SHAPE_FAMILIES, layerSlot, shapeFamily } from './graphEncoding';

describe('layerSlot', () => {
  it('maps the four layers to the four chart series', () => {
    expect(layerSlot('code')).toBe(0);
    expect(layerSlot('service')).toBe(1);
    expect(layerSlot('data')).toBe(2);
    expect(layerSlot('product')).toBe(3);
    expect(layerSlot('domain')).toBe(3);
  });

  it('ignores case and surrounding space', () => {
    expect(layerSlot('  Code ')).toBe(0);
  });

  it('answers null for any other layer, which takes the muted colour', () => {
    expect(layerSlot('application')).toBeNull();
    expect(layerSlot('')).toBeNull();
  });

  it('names every slot exactly once in the legend', () => {
    expect(LAYER_GROUPS.map((group) => group.slot)).toEqual([0, 1, 2, 3]);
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
