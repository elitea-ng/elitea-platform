import { useContext, useState, type ReactNode } from 'react';
import TextField from '@mui/material/TextField';
import { t } from '@/shared/i18n';
import { FlowEditorContext } from '../../lib/flow-editor/flowEditorContext';
import { batchUpdateYamlNode } from '../../lib/flow-editor/helpers/flowEditor.helpers';
import { formatCodePackageLock, parseCodePackageLock } from '../../lib/flow-editor/helpers/codePackageLock.helpers';

interface Props { readonly id: string; readonly disabled: boolean; }

/**
 * #3493 — the author's package lock. Preparation fails when a resolved
 * package's integrity differs from a pinned one. Only a parsed edit writes
 * the YAML; clearing the text removes the key (null is not a lock).
 */
export function CodePackageLockField({ id, disabled }: Props): ReactNode {
  const context = useContext(FlowEditorContext);
  const node = context?.yamlJsonObject.nodes?.find(candidate => candidate.id === id);
  const saved = formatCodePackageLock(node?.['package_lock']);
  const [text, setText] = useState(saved);
  const [invalid, setInvalid] = useState(false);
  if (!context || !node) return null;
  const commit = (): void => {
    const lock = parseCodePackageLock(text);
    setInvalid(lock === null);
    if (lock === null || disabled || formatCodePackageLock(lock) === saved) return;
    batchUpdateYamlNode(id, { package_lock: lock }, context.yamlJsonObject, context.setYamlJsonObject);
  };
  return (
    <TextField
      className="nodrag nopan nowheel"
      size="small"
      fullWidth
      multiline
      minRows={2}
      label={t('pipelines.flowEditor.codeNode.packageLock', 'Package lock')}
      placeholder={t('pipelines.flowEditor.codeNode.packageLockPlaceholder', 'is-number@7.0.0 sha512-…')}
      value={text}
      disabled={disabled}
      error={invalid}
      helperText={invalid
        ? t('pipelines.flowEditor.codeNode.packageLockInvalid', 'Use one "<package>@<version> <integrity>" pair per line.')
        : t('pipelines.flowEditor.codeNode.packageLockHelp', 'Optional. Preparation fails when a resolved package differs from a pinned integrity.')}
      onChange={event => setText(event.target.value)}
      onBlur={commit}
    />
  );
}
