import sharp from 'sharp';
import { describe, expect, it } from 'vitest';

import { compressPng, recompressFiles, samePixels } from './png-lossless.mjs';

/** A small PNG written at the lowest deflate level, so there is room to repack it. */
async function loose(width, height, fill) {
  const raw = Buffer.alloc(width * height * 4);
  for (let i = 0; i < width * height; i += 1) raw.writeUInt32BE(fill(i) >>> 0, i * 4);
  return sharp(raw, { raw: { width, height, channels: 4 } }).png({ compressionLevel: 0 }).toBuffer();
}

const stripes = (i) => (i % 7 < 3 ? 0x336699ff : 0xffffffff);

describe('samePixels', () => {
  it('is true for the same pixels in a different encoding', async () => {
    const a = await loose(16, 16, stripes);
    const b = await sharp(a).png({ compressionLevel: 9 }).toBuffer();
    expect(b.equals(a)).toBe(false);
    expect(await samePixels(a, b)).toBe(true);
  });

  it('is false for one changed pixel', async () => {
    const a = await loose(16, 16, stripes);
    const b = await loose(16, 16, (i) => (i === 5 ? 0x000000ff : stripes(i)));
    expect(await samePixels(a, b)).toBe(false);
  });

  it('is false for a different size', async () => {
    const a = await loose(16, 16, stripes);
    const b = await loose(8, 32, stripes);
    expect(await samePixels(a, b)).toBe(false);
  });

  it('counts a changed alpha value as a different pixel', async () => {
    const a = await loose(4, 4, () => 0x336699ff);
    const b = await loose(4, 4, () => 0x33669980);
    expect(await samePixels(a, b)).toBe(false);
  });
});

describe('compressPng', () => {
  it('returns a smaller file with the pixels of the original', async () => {
    const input = await loose(64, 64, stripes);
    const { output, before, after } = await compressPng(input);
    expect(after).toBeLessThan(before);
    expect(before).toBe(input.length);
    expect(after).toBe(output.length);
    expect(await samePixels(input, output)).toBe(true);
  });

  it('keeps the original when nothing is smaller', async () => {
    const tight = await sharp(await loose(64, 64, stripes)).png({ compressionLevel: 9, adaptiveFiltering: true }).toBuffer();
    const again = await compressPng(tight);
    const best = await compressPng(again.output);
    expect(best.output.equals(again.output)).toBe(true);
    expect(best.after).toBe(best.before);
  });
});

describe('recompressFiles', () => {
  async function store(names) {
    const files = new Map();
    for (const name of names) files.set(name, await loose(48, 48, stripes));
    const written = [];
    return {
      files,
      written,
      read: async (path) => files.get(path),
      write: async (path, data) => {
        written.push(path);
        files.set(path, data);
      },
    };
  }
  const sum = (files) => [...files.values()].reduce((bytes, data) => bytes + data.length, 0);

  it('rewrites the mandatory paths and the optional ones while the total is above the target', async () => {
    const s = await store(['a.png', 'b.png', 'c.png']);
    const total = sum(s.files);
    const result = await recompressFiles({ mandatory: ['a.png'], optional: ['b.png', 'c.png'], total, target: 0, read: s.read, write: s.write });
    expect(s.written).toEqual(['a.png', 'b.png', 'c.png']);
    expect(result.rewritten).toHaveLength(3);
    expect(result.total).toBe(sum(s.files));
    expect(result.skipped).toBe(0);
  });

  it('stops taking optional paths once the total reaches the target, but never skips a mandatory one', async () => {
    const s = await store(['a.png', 'b.png', 'c.png']);
    const total = sum(s.files);
    const result = await recompressFiles({ mandatory: ['a.png'], optional: ['b.png', 'c.png'], total, target: total, read: s.read, write: s.write });
    expect(s.written).toEqual(['a.png']);
    expect(result.total).toBeLessThan(total);
  });

  it('writes nothing for a file that cannot get smaller, and counts it', async () => {
    const s = await store(['a.png']);
    await recompressFiles({ mandatory: ['a.png'], optional: [], total: sum(s.files), target: 0, read: s.read, write: s.write });
    s.written.length = 0;
    const again = await recompressFiles({ mandatory: ['a.png'], optional: [], total: sum(s.files), target: 0, read: s.read, write: s.write });
    expect(s.written).toEqual([]);
    expect(again.skipped).toBe(1);
    expect(again.rewritten).toEqual([]);
  });
});
