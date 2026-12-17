/**
 * Cytoscape and its fcose layout, loaded only when a canvas mounts (#3972).
 *
 * A DYNAMIC IMPORT, so both land in a chunk of their own: about 140 KiB gzip
 * that no other screen pays for, and that this one pays for only when its
 * Graph tab is open. Loaded once per page; a failed load is forgotten, so the
 * next mount tries again instead of failing for the rest of the session.
 */
import type { Core, CytoscapeOptions } from 'cytoscape';

/** What the loaded module gives: build an instance. */
export type CytoscapeFactory = (options: CytoscapeOptions) => Core;

let loading: Promise<CytoscapeFactory> | undefined;

export function loadCytoscape(): Promise<CytoscapeFactory> {
  loading ??= Promise.all([import('cytoscape'), import('cytoscape-fcose')])
    .then(([core, fcose]) => {
      core.default.use(fcose.default);
      return (options: CytoscapeOptions) => core.default(options);
    })
    .catch((reason: unknown) => {
      loading = undefined;
      throw reason;
    });
  return loading;
}
