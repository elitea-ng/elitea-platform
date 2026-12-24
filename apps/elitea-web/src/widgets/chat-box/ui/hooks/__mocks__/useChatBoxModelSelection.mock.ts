import { vi } from 'vitest';

vi.mock('@/shared/api/configurationsApi', () => ({
  useListModelsQuery: () => ({ data: { items: [
    { id: 'default', name: 'default-model', project_id: '00000009-0000-4000-8001-000000000000' },
    { id: 'shared', name: 'pipeline-model', project_id: '00000001-0000-4000-8001-000000000000', display_name: 'Shared model' },
    { id: 'private', name: 'pipeline-model', project_id: '00000009-0000-4000-8001-000000000000', display_name: 'Private model' },
    { id: 'restricted', name: 'claude-sonnet-5', project_id: '00000001-0000-4000-8001-000000000000', supports_reasoning: false },
  ] } }),
}));
