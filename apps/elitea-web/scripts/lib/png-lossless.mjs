/**
 * png-lossless.mjs — store a PNG baseline in fewer bytes without changing one pixel.
 *
 * The visual baselines weigh against a byte budget (`check-visual-coverage.mjs`),
 * and PNGs do not delta-compress: every revision is a full copy in history. A
 * baseline written by a browser is not packed as tightly as PNG allows, so the
 * same pixels can be stored in about a fifth fewer bytes by re-encoding at the
 * highest deflate level.
 *
 * The rule that makes this safe to run on a baseline: the candidate is only ever
 * chosen when its decoded pixels (and size, and channels) are byte for byte the
 * original's. A candidate that differs, or is not smaller, is dropped, and the
 * original stays. Nothing here is lossy: no palette, no quantising.
 *
 * Pure of the file system: `recompressFiles` takes `read` and `write`, so the
 * test runs it on memory and the CLI (`scripts/recompress-baselines.mjs`) on disk.
 */
import sharp from 'sharp';

/** The two encoder settings that are lossless and worth trying; the smaller result wins. */
const ENCODINGS = [
  { compressionLevel: 9, adaptiveFiltering: false, effort: 10, palette: false },
  { compressionLevel: 9, adaptiveFiltering: true, palette: false },
];

async function decoded(buffer) {
  const { data, info } = await sharp(buffer).ensureAlpha().raw().toBuffer({ resolveWithObject: true });
  return { data, width: info.width, height: info.height };
}

/** True when both PNGs decode to the same size and the same bytes of pixels (alpha included). */
export async function samePixels(first, second) {
  const [a, b] = await Promise.all([decoded(first), decoded(second)]);
  return a.width === b.width && a.height === b.height && a.data.equals(b.data);
}

/**
 * The smallest PNG with the pixels of `input`: the original when no encoding is smaller
 * or when a smaller one would change a pixel.
 */
export async function compressPng(input) {
  let best = input;
  for (const encoding of ENCODINGS) {
    const candidate = await sharp(input).png(encoding).toBuffer();
    if (candidate.length < best.length && (await samePixels(input, candidate))) best = candidate;
  }
  return { output: best, before: input.length, after: best.length };
}

/**
 * Recompress `mandatory` paths, then `optional` ones in the order given, the
 * optional ones only while the running total is above `target`.
 *
 * @param {object} options
 * @param {string[]} options.mandatory paths always processed
 * @param {string[]} options.optional  paths processed in order until the total reaches `target`
 * @param {number} options.total       bytes of all baselines before this run
 * @param {number} options.target      stop taking optional paths at or below this many bytes
 * @param {(path: string) => Promise<Buffer>} options.read
 * @param {(path: string, data: Buffer) => Promise<void>} options.write
 * @returns {Promise<{ total: number, rewritten: { path: string, before: number, after: number }[], skipped: number }>}
 */
export async function recompressFiles({ mandatory, optional, total, target, read, write }) {
  const rewritten = [];
  let running = total;
  let skipped = 0;
  const queue = [...mandatory.map((path) => ({ path, required: true })), ...optional.map((path) => ({ path, required: false }))];
  for (const { path, required } of queue) {
    if (!required && running <= target) break;
    const { output, before, after } = await compressPng(await read(path));
    if (after >= before) {
      skipped += 1;
      continue;
    }
    await write(path, output);
    rewritten.push({ path, before, after });
    running -= before - after;
  }
  return { total: running, rewritten, skipped };
}
