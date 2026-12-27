import { createContext, useContext, type ReactNode } from 'react';

/** What a page's credential picker needs to draw one credential field of a toolkit. */
interface ImportCredentialPickerField {
  readonly projectId: string | undefined;
  readonly label: string;
  /** The credential types the field accepts: the picker lists only credentials of these types. */
  readonly configurationTypes: readonly string[];
  /** `{elitea_title, private}` of the chosen credential, or nothing. */
  readonly value: unknown;
  readonly onChange: (value: unknown) => void;
}

export type RenderImportCredentialPicker = (field: ImportCredentialPickerField) => ReactNode;

const PickerContext = createContext<RenderImportCredentialPicker | undefined>(undefined);

/**
 * The credential picker of the toolkit pages, handed to the import dialog by the
 * page that mounts it (#4113). A feature cannot import another slice or a page, so
 * the page composes the picker, as it does for the toolkit form. Without it the
 * setup step says the credential is chosen later, on the toolkit.
 */
export function ImportCredentialPickerProvider({ render, children }: { readonly render: RenderImportCredentialPicker; readonly children: ReactNode }): ReactNode {
  return <PickerContext.Provider value={render}>{children}</PickerContext.Provider>;
}

export function useImportCredentialPicker(): RenderImportCredentialPicker | undefined {
  return useContext(PickerContext);
}
