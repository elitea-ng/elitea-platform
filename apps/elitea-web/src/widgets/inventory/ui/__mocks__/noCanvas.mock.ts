/**
 * Makes Cytoscape fail to start, as a page without a canvas would see it, so
 * a workspace test mounts the Graph tab without one (R-M1: `vi.mock` lives
 * only under `__mocks__/`). The Graph tab then shows its "could not be
 * loaded" notice; the canvas itself is tested in `features/inventory-graph`.
 *
 * Import this module BEFORE the module under test.
 */
import { vi } from 'vitest';

vi.mock('cytoscape', () => ({
  default: {
    use: () => {
      throw new Error('jsdom has no canvas');
    },
  },
}));
vi.mock('cytoscape-fcose', () => ({ default: {} }));
