import { t } from '@/shared/i18n';

/**
 * Why an agent with Swarm Mode on cannot be added as a tool (issue 3425). One wording for the
 * disabled + Agent row and for the click-time guard behind it, so the two never disagree.
 */
export function swarmRefusalMessage(name: string): string {
  return t(
    'agents.toolMenu.swarmAgentDisabled',
    '"{{name}}" has Swarm Mode enabled and cannot be added as a tool. Swarm agents are only supported in direct chat.',
    { name },
  );
}
