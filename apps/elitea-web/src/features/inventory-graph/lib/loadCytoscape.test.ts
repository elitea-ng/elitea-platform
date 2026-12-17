/**
 * Loading Cytoscape lazily (#3972): the library and its layout are fetched
 * only when a canvas mounts, fcose is registered once, and a failed fetch is
 * forgotten so the next mount tries again.
 */
import { cytoscapeDouble } from './__mocks__/cytoscape.mock';

import { beforeEach, describe, expect, it, vi } from 'vitest';

beforeEach(() => {
  vi.resetModules();
  cytoscapeDouble.reset();
});

describe('loadCytoscape', () => {
  it('registers fcose once and builds instances from the factory', async () => {
    const { loadCytoscape } = await import('./loadCytoscape');
    const factory = await loadCytoscape();
    await loadCytoscape();
    expect(cytoscapeDouble.registered).toEqual(['fcose-extension']);
    factory({ elements: [] });
    expect(cytoscapeDouble.created).toHaveLength(1);
  });

  it('tries again after a failed load', async () => {
    const { loadCytoscape } = await import('./loadCytoscape');
    cytoscapeDouble.failNextUse = true;
    await expect(loadCytoscape()).rejects.toThrow('register failed');
    await expect(loadCytoscape()).resolves.toBeTypeOf('function');
  });
});
