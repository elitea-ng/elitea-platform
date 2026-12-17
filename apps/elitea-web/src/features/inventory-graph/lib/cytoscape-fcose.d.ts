/**
 * `cytoscape-fcose` ships no types. It is a Cytoscape extension: one default
 * export that `cytoscape.use()` registers, after which `layout({name:
 * 'fcose'})` works. Declared here, next to the one module that loads it.
 */
declare module 'cytoscape-fcose' {
  import type { Ext } from 'cytoscape';

  const fcose: Ext;
  export default fcose;
}
