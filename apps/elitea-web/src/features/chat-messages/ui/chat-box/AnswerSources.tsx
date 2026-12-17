import { useMemo } from 'react';

import { toolOutputObject, wikiToolkitIdOf } from '@elitea/client-core/wiki';

import { sourceLinks } from '@/entities/wiki';
import { SourceChipList } from '@/shared/ui/source-chip';

interface ToolActionLike {
  readonly toolOutputs?: unknown;
  readonly content?: unknown;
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
    () => sourceLinks.chipsFromText(answer, {
      // An action's own output first, its content when the output is not an object.
      toolkitId: wikiToolkitIdOf(toolActions.map((action) => toolOutputObject(action.toolOutputs) ?? action.content)),
    }),
    [answer, toolActions],
  );
  return <SourceChipList sources={sources} testId="answer-sources" />;
}
