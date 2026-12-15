/**
 * Whether the pipeline node panel's YAML view holds text that does not parse (#3785). The panel writes it; both Save
 * controls (canvas and page) read it, so it lives in `shared/` rather than behind the `features/pipelines` barrel.
 * Lazy singleton (R-S2: no store created at module scope).
 */
import { create, type StoreApi, type UseBoundStore } from 'zustand';

interface NodeYamlInvalidState {
  readonly invalid: boolean;
  readonly setInvalid: (invalid: boolean) => void;
}

let instance: UseBoundStore<StoreApi<NodeYamlInvalidState>> | undefined;

function resolveStore(): UseBoundStore<StoreApi<NodeYamlInvalidState>> {
  instance ??= create<NodeYamlInvalidState>((set) => ({ invalid: false, setInvalid: (invalid) => set({ invalid }) }));
  return instance;
}

/** `true` while the open node's YAML view is invalid; Save stays off. */
export function useNodeYamlInvalid(): boolean {
  return resolveStore()((state) => state.invalid);
}

export function setNodeYamlInvalid(invalid: boolean): void {
  resolveStore().getState().setInvalid(invalid);
}

export function isNodeYamlInvalid(): boolean {
  return resolveStore().getState().invalid;
}
