/**
 * What an agent's answer did to agents and memory, under the answer:
 *
 * - the "remembered" chips (ADR-0050 decision 1b, issue 1608), rendered by
 *   the agent-memory slice;
 * - the entity a builder call created or updated (#3743);
 * - the proposal cards (ADR-0050 decision 5a, issue 1615), rendered by the
 *   agent-proposals slice.
 *
 * The chat lends both the trace-step body loader so neither slice imports
 * this one.
 */
import type { ReactNode } from 'react';

import { RememberedChips, type RememberToolAction } from '@/features/agent-memory';
import { ProposalCards } from '@/features/agent-proposals';

import type { BuilderEntityOpener } from '../../lib/builderResult';
import { useTraceStepDetail } from '../../model/traceStepDetail';
import { BuilderResultChips } from './BuilderResultChips';
import type { AgentId } from '@elitea/client-core/ids';

export interface AnswerRememberedChipsProps {
  readonly toolActions: readonly RememberToolAction[];
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  readonly agentName: string | undefined;
  readonly onOpenBuilderEntity?: BuilderEntityOpener | undefined;
}

export function AnswerRememberedChips({ toolActions, projectId, applicationId, agentName, onOpenBuilderEntity }: AnswerRememberedChipsProps): ReactNode {
  return (
    <>
      <RememberedChips toolActions={toolActions} projectId={projectId} applicationId={applicationId} agentName={agentName} useStepBody={useTraceStepDetail} />
      <BuilderResultChips toolActions={toolActions} onOpenEntity={onOpenBuilderEntity} />
      <ProposalCards toolActions={toolActions} projectId={projectId} agentName={agentName} useStepBody={useTraceStepDetail} />
    </>
  );
}
