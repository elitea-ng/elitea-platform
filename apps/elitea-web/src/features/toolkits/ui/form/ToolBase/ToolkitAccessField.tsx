import type { ReactNode } from 'react';

import { t } from '@/shared/i18n';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import { READ_ONLY, READ_WRITE, accessOf, permissionsFor, withoutChangeTools } from './toolkitAccess';
import type { EditToolField, ToolPropertySchema } from './types';

/** What the field reads of the dispatcher's context. Structural, so this file does not import the dispatcher (which imports this one). */
interface ToolkitAccessContext {
  readonly key: string;
  readonly schema: ToolPropertySchema;
  readonly settings: Readonly<Record<string, unknown>>;
  readonly editField: EditToolField;
  readonly buildEditFieldPath: (fieldKey: string) => string;
  readonly effectiveDisabled: boolean;
  readonly errorText: string | undefined;
}

/**
 * The Access field of a toolkit (`toolkitAccess.ts`). The text under it names the
 * permissions the credential needs. Read only also takes the tools that change
 * something out of the selection, so the saved toolkit names only tools it has.
 */
export function renderToolkitAccess(ctx: ToolkitAccessContext): ReactNode {
  const access = accessOf(ctx.schema, ctx.settings[ctx.key]);
  const permissions = permissionsFor(ctx.schema, access);

  const handleChange = (picked: string): void => {
    const next = accessOf(ctx.schema, picked);
    ctx.editField(ctx.buildEditFieldPath(ctx.key), next);
    const selected = ctx.settings['selected_tools'];
    if (next !== READ_ONLY || !Array.isArray(selected)) return;
    ctx.editField(ctx.buildEditFieldPath('selected_tools'), withoutChangeTools(ctx.schema, selected as readonly string[]));
  };

  return (
    <SingleSelect
      label={t('features.toolkits.toolBase.access.label', 'Access')}
      value={access}
      onChange={handleChange}
      options={[
        { label: t('features.toolkits.toolBase.access.readOnly', 'Read only'), value: READ_ONLY },
        { label: t('features.toolkits.toolBase.access.readWrite', 'Read and write'), value: READ_WRITE },
      ]}
      disabled={ctx.effectiveDisabled}
      {...(ctx.errorText !== undefined ? { error: ctx.errorText } : {})}
      field={{
        helperText:
          access === READ_WRITE
            ? t(
                'features.toolkits.toolBase.access.readWriteHint',
                'The toolkit can read and make changes. The credential needs these permissions: {{permissions}}.',
                { permissions },
              )
            : t(
                'features.toolkits.toolBase.access.readOnlyHint',
                'The toolkit can only read. The credential needs these permissions: {{permissions}}.',
                { permissions },
              ),
      }}
      sx={fieldSx}
    />
  );
}

const fieldSx = { marginTop: 1 };
