/**
 * The steps of one case (issue 2011, step B): each sub-agent step under the step
 * that started it (issue 4154), and each tool call with its arguments (issue
 * 4147) and its output.
 *
 * The server masks and cuts the arguments, and leaves them out for a reader who
 * may not read the run evidence. A run stored before it recorded agents shows the
 * flat list: no nesting, name or argument is made up.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { formatMs } from '../lib/insightsFormat';
import { groupSteps, type CaseTrajectory, type StepNode, type TrajectoryItem } from '../lib/trajectory';

const listSx: SxProps<Theme> = { margin: 0, paddingLeft: 3 };
const blockSx: SxProps<Theme> = { margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' };

function itemLabel(item: TrajectoryItem): string {
  const target = item.name === '' ? item.kind : `${item.kind} ${item.name}`;
  return item.durationMs === undefined ? target : `${target} (${formatMs(item.durationMs)})`;
}

function subAgentLabel(agent: string | undefined): string {
  return agent === undefined
    ? t('features.agentEvaluation.trajectory.subAgentUnnamed', 'Sub-agent')
    : t('features.agentEvaluation.trajectory.subAgent', 'Sub-agent {{name}}', { name: agent });
}

function StepText({ label, value, testId }: { readonly label: string; readonly value: string; readonly testId: string }): ReactNode {
  return (
    <Box data-testid={testId}>
      <Typography variant="bodySmall" component="div" color="role.text">
        {label}
      </Typography>
      <Typography variant="bodySmall" component="pre" color="role.text" sx={blockSx}>
        {value}
      </Typography>
    </Box>
  );
}

function StepRow({ node }: { readonly node: StepNode }): ReactNode {
  const { item, children } = node;
  return (
    <li>
      <Typography variant="bodySmall" component="span" sx={item.error === undefined ? undefined : { color: 'role.danger' }}>
        {itemLabel(item)}
        {item.error === undefined ? '' : `: ${item.error}`}
      </Typography>
      {item.input !== undefined && (
        <StepText label={t('features.agentEvaluation.trajectory.arguments', 'Input')} value={item.input} testId={`trajectory-arguments-${item.seq}`} />
      )}
      {item.output !== undefined && (
        <StepText label={t('features.agentEvaluation.trajectory.output', 'Output')} value={item.output} testId={`trajectory-output-${item.seq}`} />
      )}
      {children.length > 0 && (
        <Box data-testid={`trajectory-children-${item.seq}`}>
          <Typography variant="bodySmall" component="div" color="role.text">
            {subAgentLabel(children[0]?.item.agent)}
          </Typography>
          <StepNodes nodes={children} />
        </Box>
      )}
    </li>
  );
}

function StepNodes({ nodes }: { readonly nodes: readonly StepNode[] }): ReactNode {
  return (
    <Box component="ol" sx={listSx}>
      {nodes.map((node) => (
        <StepRow key={node.item.seq} node={node} />
      ))}
    </Box>
  );
}

export function TrajectorySteps({ entry }: { readonly entry: CaseTrajectory }): ReactNode {
  return (
    <Box data-testid={`trajectory-steps-${entry.caseId}`}>
      {groupSteps(entry.items).map((group) => (
        <Box key={group.nodes[0]?.item.seq}>
          {group.orphanOf !== undefined && (
            <Typography variant="bodySmall" component="div" color="role.text">
              {t('features.agentEvaluation.trajectory.orphanSteps', '{{agent}} (the step that started it is not recorded)', {
                agent: subAgentLabel(group.orphanOf.agent),
              })}
            </Typography>
          )}
          <StepNodes nodes={group.nodes} />
        </Box>
      ))}
      {entry.truncated && (
        <Typography variant="bodySmall" color="role.text" component="div">
          {t('features.agentEvaluation.trajectory.truncated', 'Only the first steps are listed; the counts cover every step.')}
        </Typography>
      )}
    </Box>
  );
}
