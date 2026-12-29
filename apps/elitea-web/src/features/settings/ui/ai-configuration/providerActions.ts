import type { ModelRow, ProviderGroup, ProviderRow } from '../../lib/ai-configuration/providerModel';

export type AddKind = 'provider' | 'model';

/** What the rows of the AI Providers page can ask the page to do. The page owns the navigation, the dialogs and the writes. */
export interface PageActions {
  readonly editModel: (row: ModelRow) => void;
  readonly editProvider: (row: ProviderRow) => void;
  /** Re-validate one stored connection (a provider or a model). */
  readonly check: (id: string) => void;
  readonly setDefault: (row: ModelRow) => void;
  readonly removeModel: (row: ModelRow) => void;
  readonly removeProvider: (group: ProviderGroup) => void;
  /** Open the add dialog on its provider or its model part. */
  readonly openAdd: (kind: AddKind) => void;
}
