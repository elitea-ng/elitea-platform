import type { ReactNode } from 'react';
import { memo } from 'react';

import type { NodeProps } from '@xyflow/react';

import type { FlowNode } from '../../lib/flow-editor/reactFlowTypes';
import { ExtensionNodeShell } from '../settings/graph-extensions/ExtensionNodeShell';
import { DbActionSettings } from '../settings/db-action/DbActionSettings';

export const DbNode = memo(function DbNode(props: NodeProps<FlowNode>): ReactNode {
  return (
    <ExtensionNodeShell
      {...props}
      renderSettings={(settings) => <DbActionSettings {...settings} />}
    />
  );
});
