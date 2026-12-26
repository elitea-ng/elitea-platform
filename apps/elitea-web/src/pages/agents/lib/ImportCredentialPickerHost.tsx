import { useCallback, type ReactNode } from 'react';

import { ToolkitCredentialPicker } from '@/pages/toolkits/lib/credentialPicker';
import { ImportCredentialPickerProvider, type RenderImportCredentialPicker } from '@/shared/lib/importCredentialPicker';

/**
 * Gives the import dialogs below it the toolkit pages' credential picker (#4113): the
 * team setup step asks for one credential per toolkit, and the picker lists only the
 * credentials the person may use and of the type the toolkit needs, as it does on the
 * toolkit form. A feature cannot import a page, so the page composes it.
 */
export function ImportCredentialPickerHost({ children }: { readonly children: ReactNode }): ReactNode {
  const render = useCallback<RenderImportCredentialPicker>(
    (field) => (
      <ToolkitCredentialPicker
        projectId={field.projectId}
        section="credentials"
        configurationTypes={field.configurationTypes}
        value={field.value}
        onChange={field.onChange}
        field={{ label: field.label, error: false, helperText: undefined, disabled: false }}
        isCreating={false}
      />
    ),
    [],
  );
  return <ImportCredentialPickerProvider render={render}>{children}</ImportCredentialPickerProvider>;
}
