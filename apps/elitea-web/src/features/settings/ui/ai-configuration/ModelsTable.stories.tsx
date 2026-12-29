import type { Meta, StoryObj } from '@storybook/react-vite';
import { fn } from 'storybook/test';

import type { ModelRow } from '../../lib/ai-configuration/providerModel';

import { ModelsTable } from './ModelsTable';

const base: ModelRow = {
  id: 'm1',
  name: 'gpt-4o',
  origin: 'own',
  ownerProjectId: 'p',
  status: 'ready',
  editable: true,
  modelName: 'gpt-4o',
  purpose: 'llm',
  providerRef: 'main_openai',
  isDefault: true,
  tiers: ['high'],
  onlyOfPurpose: false,
  capabilities: ['vision', 'function_calling'],
};

const actions = {
  editModel: fn(),
  editProvider: fn(),
  check: fn(),
  setDefault: fn(),
  removeModel: fn(),
  removeProvider: fn(),
  openAdd: fn(),
};

const meta = {
  title: 'Settings/AI Providers/ModelsTable',
  component: ModelsTable,
  args: { providerKey: 'main', providerName: 'main_openai', actions, canSetDefault: true, checkingId: undefined, rows: [base] },
} satisfies Meta<typeof ModelsTable>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Mixed: Story = {
  args: {
    rows: [
      base,
      { ...base, id: 'm2', name: 'o3', isDefault: false, tiers: [], status: 'failed', statusMessage: 'Invalid key' },
      { ...base, id: 'm3', name: 'embed-1', purpose: 'embedding', isDefault: false, tiers: [], onlyOfPurpose: true, capabilities: [] },
    ],
  },
};

export const ReadOnlyPlatformModel: Story = {
  args: { canSetDefault: false, rows: [{ ...base, origin: 'platform', editable: false, readOnlyReason: 'origin', isDefault: false }] },
};
