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

function objectOf(raw: unknown): Record<string, unknown> | undefined {
  let value = raw;
  for (let depth = 0; depth < 3 && typeof value === 'string'; depth += 1) {
    try {
      value = JSON.parse(value) as unknown;
    } catch {
      return undefined;
    }
  }
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

/** The wiki toolkit the answer was produced from, or null when no `wikis_query` call says. */
function wikiToolkitIdOf(toolActions: readonly ToolActionLike[]): string | null {
  for (const action of toolActions) {
    const output = objectOf(action.toolOutputs) ?? objectOf(action.content);
    const id = output?.['toolkit_id'];
    if (output?.['toolkit_type'] === WIKI_QUERY_TOOLKIT && (typeof id === 'string' || typeof id === 'number') && String(id) !== '') {
      return String(id);
    }
  }
  return null;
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
