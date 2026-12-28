/** Types for `test-guids.mjs` — see that file for what the ids are for. */
export declare const DEFAULT_PROJECT_NAME: 'Default Project';
export declare const PUBLIC_PROJECT_GUID: string;
export declare const RIG_FILE: 'rig.json';
export declare function testGuid(n: number | bigint): string;
export declare function readRigFile(
  stateDir: string,
  read: (path: string) => string,
): { readonly defaultProjectId: string } | undefined;
