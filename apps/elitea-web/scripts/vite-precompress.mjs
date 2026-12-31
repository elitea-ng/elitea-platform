/**
 * Pre-compressed files for the web image (#4857): `vite.config.ts`'s
 * `elitea-precompress` plugin writes `<file>.gz` beside every script, style,
 * icon, data and WebAssembly file of the app build. nginx serves it with
 * `gzip_static on` (`nginx/spa.conf`) to a caller that accepts gzip, so the
 * pod no longer compresses the same bytes on every request, and a build can
 * afford the slowest level because it runs once.
 *
 * Rules:
 *  - Only the extensions in PRECOMPRESSED_EXTENSIONS. HTML is left out: the
 *    shell is `no-store` and tiny, and the docs site brings its own files.
 *  - A `.gz` is written only when it is smaller than the file. A file that does
 *    not shrink is served as it is, which is what a caller would get anyway.
 *  - The original is never touched, so a caller that does not accept gzip, and
 *    the native stacks that serve the folder without `gzip_static`, read the
 *    same bytes as before.
 */
import { gzipSync, constants } from 'node:zlib';
import { readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import { extname, join, resolve } from 'node:path';

/** The extensions that get a `.gz`: script, style, icon, data, WebAssembly, web manifest. */
export const PRECOMPRESSED_EXTENSIONS = ['.js', '.css', '.svg', '.json', '.wasm', '.webmanifest'];

/** Every file under `root` that would get a `.gz`, as absolute paths. */
export function precompressible(root) {
  const found = [];
  for (const entry of readdirSync(root)) {
    const path = join(root, entry);
    if (statSync(path).isDirectory()) found.push(...precompressible(path));
    else if (PRECOMPRESSED_EXTENSIONS.includes(extname(entry).toLowerCase())) found.push(path);
  }
  return found;
}

/** Writes the `.gz` files under `root`; returns the paths it wrote. */
export function precompressDirectory(root) {
  const written = [];
  for (const path of precompressible(root)) {
    const original = readFileSync(path);
    const packed = gzipSync(original, { level: constants.Z_BEST_COMPRESSION });
    if (packed.length >= original.length) continue;
    writeFileSync(`${path}.gz`, packed);
    written.push(`${path}.gz`);
  }
  return written;
}

/** Runs after every other plugin's `closeBundle`: the brand plugin rewrites files in the output, and a `.gz` of the old bytes would outlive them. */
export function precompressPlugin() {
  let outDir = '';
  return {
    name: 'elitea-precompress',
    apply: 'build',
    configResolved(config) {
      outDir = resolve(config.root, config.build.outDir);
    },
    closeBundle: {
      order: 'post',
      handler() {
        if (outDir !== '') precompressDirectory(outDir);
      },
    },
  };
}
