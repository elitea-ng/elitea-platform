import { useMemo } from 'react';

import { sourceChipsFromText } from '@/entities/wiki';
import { SourceChipList } from '@/shared/ui/source-chip';

/**
 * The tool that queries a DeepWiki. Its output is JSON
 * `{"output": "<answer>", "toolkit_id": "41", "toolkit_type": "wikis_query", …}`,
 * which is where a wiki chip learns which wiki to open.
 */
const WIKI_QUERY_TOOLKIT = 'wikis_query';

interface ToolActionLike {
  readonly toolOutputs?: unknown;
  readonly content?: unknown;
}

/** `text` as JSON, or the one JSON object it wraps (a tool result inside an `<untrusted …>` envelope). */
function parsed(text: string): unknown {
  try {
    return JSON.parse(text) as unknown;
  } catch {
    const start = text.indexOf('{');
    const end = text.lastIndexOf('}');
    if (start < 0 || end <= start) return undefined;
    try {
      return JSON.parse(text.slice(start, end + 1)) as unknown;
    } catch {
      return undefined;
    }
  }
}

function objectOf(raw: unknown): Record<string, unknown> | undefined {
  let value = raw;
  for (let depth = 0; depth < 3 && typeof value === 'string'; depth += 1) {
    value = parsed(value);
  }
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

/**
 * The wiki toolkit the answer was produced from, or null when no `wikis_query`
 * call says, or when calls to more than one wiki did: a marker does not name
 * its wiki, so a chip is then a label rather than a link to the wrong one.
 */
function wikiToolkitIdOf(toolActions: readonly ToolActionLike[]): string | null {
  const ids = new Set<string>();
  for (const action of toolActions) {
    const output = objectOf(action.toolOutputs) ?? objectOf(action.content);
    const id = output?.['toolkit_id'];
    if (output?.['toolkit_type'] === WIKI_QUERY_TOOLKIT && (typeof id === 'string' || typeof id === 'number') && String(id) !== '') {
      ids.add(String(id));
    }
  }
  return ids.size === 1 ? [...ids][0] ?? null : null;
}

interface AnswerSourcesProps {
  readonly answer: string;
  readonly toolActions: readonly ToolActionLike[];
}

/**
 * The "Sources" row under an answer: a chip for each `<code_source: …>`,
 * `<document_source: …>` and `<wiki_page: …>` marker the answer carries. A
 * normal chat has no wiki manifest, so a code chip is a label; a wiki chip
 * links when a `wikis_query` call named its toolkit.
 */
export function AnswerSources({ answer, toolActions }: AnswerSourcesProps): React.JSX.Element | null {
  const sources = useMemo(
    () => sourceChipsFromText(answer, { toolkitId: wikiToolkitIdOf(toolActions) }),
    [answer, toolActions],
  );
  return <SourceChipList sources={sources} testId="answer-sources" />;
}
