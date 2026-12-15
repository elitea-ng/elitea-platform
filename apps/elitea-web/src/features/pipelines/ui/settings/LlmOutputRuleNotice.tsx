import type { ReactNode } from 'react';
import { useContext } from 'react';

import Alert from '@mui/material/Alert';

import { t } from '@/shared/i18n';

import { FlowEditorContext } from '../../lib/flow-editor/flowEditorContext';
import { dataOutputs } from '../../lib/graphAdmission.nodeReads';

/**
 * Says, as soon as a second output is picked, what Save would refuse later: a
 * non-structured LLM node writes one data output (llm.rs:182, the same rule as
 * `node.structured-output`). The rule is by design; the notice only moves it
 * to the moment of choice (#3792).
 */
export function LlmOutputRuleNotice({ id }: { readonly id: string }): ReactNode {
  const yamlNode = useContext(FlowEditorContext)?.yamlJsonObject?.nodes?.find((node) => node.id === id);
  if (yamlNode === undefined || yamlNode.structured_output === true) return null;
  const count = dataOutputs(yamlNode).length;
  if (count <= 1) return null;
  return (
    <Alert
      severity="warning"
      variant="outlined"
      data-testid="llm-output-rule-notice"
    >
      {t(
        'pipelines.flowEditor.llmNode.severalOutputsNotice',
        'Several outputs need Structured output. Turn it on, or keep one output.',
      )}
    </Alert>
  );
}
