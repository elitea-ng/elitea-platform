/**
 * The code peek's one provider call (issue 3994 L1): `read_source` on the
 * Wikis toolkit reads a cited file at the wiki's commit, with the source
 * toolkit's credential, and stores nothing. The provider answers through an
 * invocation, so this starts one and polls it to its end.
 *
 * Plain async functions, not the generated hooks: those are query hooks, and
 * a POST fired as a query would read the file again on every refocus (see
 * `wikiChatApi.ts`).
 */
import { invocationIdFrom, isTerminalPoll, terminalOutcome, type InvocationPoll } from '@/entities/provider-run';
import type { ToolkitSettings } from '@/entities/wiki';
import {
  cancelDeepWikiInvocation,
  getDeepWikiInvocation,
  invokeDeepWikiTool,
} from '@/shared/api/generated/deepwiki/deepwiki';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';

import { generationParameters } from '../lib/generationParameters';
import { wireId, type ProjectId } from '@elitea/client-core/ids';

const WIKI_TOOLKIT_NAME = 'wikis';
const TOOL = 'read_source';
/** Lines shown on each side of the cited range, behind the expander. */
export const PEEK_CONTEXT_LINES = 20;
const POLL_MS = 750;
const MAX_POLLS = 240;

/** What the peek asks for. */
export interface SourceRequest {
  readonly projectId: ProjectId;
  readonly settings: ToolkitSettings;
  readonly path: string;
  readonly startLine: number | undefined;
  readonly endLine: number | undefined;
  readonly commitHash: string | null | undefined;
}

/** The lines the engine read (`source_file`). */
export interface SourceFile {
  readonly path: string;
  readonly commit: string;
  readonly start_line: number;
  readonly end_line: number;
  readonly first_line: number;
  readonly last_line: number;
  readonly total_lines: number;
  readonly truncated: boolean;
  readonly lines: readonly string[];
}

function isSourceFile(value: unknown): value is SourceFile {
  if (typeof value !== 'object' || value === null) return false;
  const file = value as Partial<SourceFile>;
  return typeof file.path === 'string' && typeof file.first_line === 'number' && Array.isArray(file.lines);
}

/** The `source_file` object of a completed result, or null. */
export function sourceFileOf(result: string): SourceFile | null {
  let objects: unknown;
  try {
    objects = JSON.parse(result);
  } catch {
    return null;
  }
  if (!Array.isArray(objects)) return null;
  for (const object of objects as readonly { object_type?: unknown; data?: unknown }[]) {
    if (object.object_type !== 'source_file' || typeof object.data !== 'string') continue;
    try {
      const parsed: unknown = JSON.parse(object.data);
      if (isSourceFile(parsed)) return parsed;
    } catch {
      return null;
    }
  }
  return null;
}

function aborted(): DOMException {
  return new DOMException('aborted', 'AbortError');
}

const pause = (ms: number, signal?: AbortSignal) =>
  new Promise<void>((resolve, reject) => {
    if (signal?.aborted) {
      reject(aborted());
      return;
    }
    const onAbort = () => {
      clearTimeout(timer);
      reject(aborted());
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    signal?.addEventListener('abort', onAbort, { once: true });
  });

/** A read nobody waits for any more is stopped, so its clone stops too. */
function stopRead(projectId: ProjectId, id: string): void {
  void cancelDeepWikiInvocation(wireId(projectId), WIKI_TOOLKIT_NAME, TOOL, id).catch(() => undefined);
}

/** The read's tool parameters: the range, its context and the commit. */
function readParameters(request: SourceRequest): Record<string, unknown> {
  return {
    path: request.path,
    ...(request.startLine === undefined ? {} : { start_line: request.startLine }),
    ...(request.endLine === undefined ? {} : { end_line: request.endLine }),
    context_lines: PEEK_CONTEXT_LINES,
    ...(request.commitHash ? { commit_hash: request.commitHash } : {}),
  };
}

/** The file a terminal poll carries, or the error it ends with. */
function fileOf(poll: InvocationPoll | undefined): SourceFile {
  const failed = t('deepwiki.peek.failed', 'The file could not be read.');
  const outcome = terminalOutcome(poll, failed);
  const file = outcome?.kind === 'completed' ? sourceFileOf(outcome.result) : null;
  if (file !== null) return file;
  throw new Error(outcome?.kind === 'failed' ? outcome.message : failed);
}

/** Read one cited range with its context. */
export async function readSource(request: SourceRequest, signal?: AbortSignal): Promise<SourceFile> {
  const parameters = generationParameters(request.settings);
  if (parameters === null)
    throw new Error(t('deepwiki.peek.noSource', 'The toolkit names no repository to read the file from.'));
  const response = await invokeDeepWikiTool(wireId(request.projectId), WIKI_TOOLKIT_NAME, TOOL, {
    configuration: { parameters },
    parameters: readParameters(request),
  });
  const id = invocationIdFrom(
    unwrapBody(response),
    t('deepwiki.peek.noInvocation', 'The provider returned no read to follow.'),
  );
  try {
    for (let attempt = 0; attempt < MAX_POLLS; attempt += 1) {
      if (signal?.aborted) throw aborted();
      const poll = unwrapBody(await getDeepWikiInvocation(wireId(request.projectId), WIKI_TOOLKIT_NAME, TOOL, id)) as
        | InvocationPoll
        | undefined;
      if (isTerminalPoll(poll)) return fileOf(poll);
      await pause(POLL_MS, signal);
    }
  } catch (cause) {
    if (signal?.aborted) stopRead(request.projectId, id);
    throw cause;
  }
  throw new Error(t('deepwiki.peek.timeout', 'Reading the file took too long.'));
}
