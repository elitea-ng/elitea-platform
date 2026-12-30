import { rewriteSystemPath } from '@/linking/nativeIntent';
import { closeSheets } from '@/linking/openSheets';

/** See src/linking/nativeIntent.ts. Must never throw (an error here crashes the app). */
export function redirectSystemPath({ path, initial }: { path: string; initial: boolean }): string | null {
  try {
    const target = rewriteSystemPath(path, initial);
    if (target !== null && !initial) closeSheets();
    return target;
  } catch {
    return '/';
  }
}
