/**
 * Read one entry of a zip archive. The skill export answers a zip when a skill
 * has package files, and only its SKILL.md is wanted from it (the other files
 * come from the package-file routes, each with a digest to check).
 *
 * Only stored and deflated entries, no zip64, and a bound on the size of the
 * entry, so that a hostile archive cannot fill memory. Entry names are matched,
 * never written to disk.
 */
import { inflateRawSync } from "node:zlib";
import { ApiError } from "./core/api.ts";

const EOCD = 0x06054b50;
const CENTRAL = 0x02014b50;
const LOCAL = 0x04034b50;

export function readZipEntry(zip: Buffer, wanted: (name: string) => boolean, maxBytes: number): Buffer | null {
  let end = -1;
  for (let i = zip.length - 22; i >= Math.max(0, zip.length - 22 - 65_535); i--) {
    if (zip.readUInt32LE(i) === EOCD) { end = i; break; }
  }
  if (end < 0) throw new ApiError("server", "The skill archive is not a zip file");
  const count = zip.readUInt16LE(end + 10);
  let offset = zip.readUInt32LE(end + 16);
  for (let n = 0; n < count; n++) {
    if (offset + 46 > zip.length || zip.readUInt32LE(offset) !== CENTRAL) throw new ApiError("server", "The skill archive is damaged");
    const method = zip.readUInt16LE(offset + 10);
    const compressed = zip.readUInt32LE(offset + 20);
    const size = zip.readUInt32LE(offset + 24);
    const nameLength = zip.readUInt16LE(offset + 28);
    const extraLength = zip.readUInt16LE(offset + 30);
    const commentLength = zip.readUInt16LE(offset + 32);
    const local = zip.readUInt32LE(offset + 42);
    const name = zip.subarray(offset + 46, offset + 46 + nameLength).toString("utf8");
    offset += 46 + nameLength + extraLength + commentLength;
    if (!wanted(name)) continue;
    if (size > maxBytes) throw new ApiError("bad-input", `${name} in the skill archive is larger than ${maxBytes} bytes`);
    if (local + 30 > zip.length || zip.readUInt32LE(local) !== LOCAL) throw new ApiError("server", "The skill archive is damaged");
    const start = local + 30 + zip.readUInt16LE(local + 26) + zip.readUInt16LE(local + 28);
    const data = zip.subarray(start, start + compressed);
    if (method === 0) return Buffer.from(data);
    if (method === 8) {
      try {
        return inflateRawSync(data, { maxOutputLength: maxBytes });
      } catch {
        throw new ApiError("server", `${name} in the skill archive could not be read`);
      }
    }
    throw new ApiError("server", "The skill archive uses a compression that is not supported");
  }
  return null;
}
