/**
 * A test-only Vite plugin: a module imported with the `?react-compiler` query
 * is compiled by React Compiler, as the production build compiles it
 * (vite.config.ts, `reactCompilerPreset()`).
 *
 * Unit tests run without the compiler, so a hook that is only correct without
 * memoisation (for example one that reads a store outside React during render)
 * passes there and breaks in the built app. A test that imports the hook with
 * this query runs the same code the built app runs.
 *
 * Like the build, it skips a function the compiler rejects, so a test that
 * needs a function compiled should check for the memo cache (`$[0] !==`).
 *
 * The compiled copy is its own module instance: import the module's other
 * exports from the same `?react-compiler` specifier, so the test drives the
 * store the compiled hook reads.
 */
import { transformAsync } from '@babel/core';
import type { Plugin } from 'vite';

const QUERY = '?react-compiler';

export function reactCompilerQuery(): Plugin {
  return {
    name: 'elitea:test-react-compiler-query',
    enforce: 'pre',
    async transform(code, id) {
      if (!id.endsWith(QUERY)) return null;
      const filename = id.slice(0, -QUERY.length);
      const result = await transformAsync(code, {
        filename,
        babelrc: false,
        configFile: false,
        parserOpts: { plugins: ['typescript', 'jsx'] },
        plugins: ['babel-plugin-react-compiler'],
      });
      if (result?.code === undefined || result.code === null) throw new Error(`React Compiler produced no output for ${filename}`);
      return { code: result.code, map: null };
    },
  };
}
