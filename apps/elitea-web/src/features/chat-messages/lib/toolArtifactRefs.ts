import { parseAttachmentFilepath } from '../ui/attachments/attachmentDownload.helpers';
import { isHtmlFileName } from '../ui/attachments/htmlPreview.helpers';

const MAX_ARTIFACT_REFS = 16;
const UNASSIGNED_BUCKET = '__undefined__';
const FILEPATH_SCHEME_RE = /filepath:(\/[^\s"'<>]+)/g;

export interface ToolArtifactRef {
  readonly key: string;
  readonly label: string;
  readonly filepath: string;
  readonly bucket: string;
  readonly filePath: string;
  readonly isHtml: boolean;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function asText(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : undefined;
}

/** Validates an artifact storage path against control chars, backslashes, and encoded/raw traversal segments. */
export function isSafeArtifactFilepath(filepath: string): boolean {
  if (typeof filepath !== 'string' || filepath.trim() === '') return false;
  if (/[\r\n\0\\]/.test(filepath)) return false;
  if (/%(?:2f|2e|5c)/i.test(filepath)) return false;
  const segments = filepath.split('/');
  for (const seg of segments) {
    if (seg === '.' || seg === '..') return false;
    try {
      const decoded = decodeURIComponent(seg);
      if (decoded === '.' || decoded === '..' || /[/\\]/.test(decoded)) return false;
    } catch {
      return false;
    }
  }
  return true;
}

const SKILL_OUT_PREFIX_RE = /^skill-out-[0-9a-f]{16}--/i;

function buildRef(rawFilepath: string, explicitName?: string): ToolArtifactRef | undefined {
  const normalized = rawFilepath.startsWith('filepath:') ? rawFilepath.slice('filepath:'.length) : rawFilepath;
  if (!isSafeArtifactFilepath(normalized)) return undefined;
  const parsed = parseAttachmentFilepath(normalized);
  if (!parsed || parsed.bucket === UNASSIGNED_BUCKET) return undefined;
  const rawBaseName = parsed.filename.split('/').pop() ?? parsed.filename;
  const baseName = rawBaseName.replace(SKILL_OUT_PREFIX_RE, '') || rawBaseName;
  const label = explicitName ?? baseName;
  return {
    key: `${parsed.bucket}/${parsed.filename}`,
    label,
    filepath: `/${parsed.bucket}/${parsed.filename}`,
    bucket: parsed.bucket,
    filePath: parsed.filename,
    isHtml: isHtmlFileName(label) || isHtmlFileName(parsed.filename),
  };
}

function collectFromRecord(
  obj: Record<string, unknown>,
  add: (ref: ToolArtifactRef | undefined) => void,
  depth: number,
): void {
  if (depth > 4) return;
  const rawPath = asText(obj['filepath']) ?? asText(obj['file_path']);
  const explicitName = asText(obj['name']) ?? asText(obj['filename']) ?? asText(obj['path']);
  const bucket = asText(obj['bucket']);
  if (rawPath !== undefined) {
    add(buildRef(rawPath, explicitName));
  } else if (bucket !== undefined && explicitName !== undefined) {
    add(buildRef(`/${bucket}/${explicitName.replace(/^\/+/, '')}`, explicitName));
  }

  for (const arrayKey of ['attachments', 'artifacts', 'files', 'generated_files'] as const) {
    const list = obj[arrayKey];
    if (!Array.isArray(list)) continue;
    for (const item of list) {
      const entry = asRecord(item);
      if (entry) collectFromRecord(entry, add, depth + 1);
    }
  }
  const nestedArtifact = asRecord(obj['artifact']);
  if (nestedArtifact && obj['schema_version'] !== 'elitea.runtime.code-debug-artifact.v1') {
    collectFromRecord(nestedArtifact, add, depth + 1);
  }
}

function tryParseJson(text: string): unknown {
  const trimmed = text.trim();
  if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) return undefined;
  try {
    return JSON.parse(trimmed) as unknown;
  } catch {
    return undefined;
  }
}

/**
 * Extracts bounded clickable artifact references from tool outputs or metadata.
 * Skips `code_debug_v1` proofs (handled by `CodeDebugArtifact`) and rejects traversal paths.
 */
export function extractToolArtifactRefs(
  output: unknown,
  toolMeta?: Readonly<Record<string, unknown>>,
): readonly ToolArtifactRef[] {
  const seen = new Set<string>();
  const refs: ToolArtifactRef[] = [];

  const add = (ref: ToolArtifactRef | undefined): void => {
    if (!ref || refs.length >= MAX_ARTIFACT_REFS || seen.has(ref.key)) return;
    seen.add(ref.key);
    refs.push(ref);
  };

  const inspectValue = (value: unknown): void => {
    if (typeof value === 'string') {
      const parsed = tryParseJson(value);
      if (parsed !== undefined) {
        inspectValue(parsed);
        return;
      }
      for (const match of value.matchAll(FILEPATH_SCHEME_RE)) {
        if (match[1]) add(buildRef(match[1]));
      }
      return;
    }
    if (Array.isArray(value)) {
      for (const item of value) {
        const rec = asRecord(item);
        if (rec) collectFromRecord(rec, add, 0);
      }
      return;
    }
    const rec = asRecord(value);
    if (rec) collectFromRecord(rec, add, 0);
  };

  inspectValue(output);
  if (toolMeta) collectFromRecord(toolMeta as Record<string, unknown>, add, 0);
  return refs;
}
