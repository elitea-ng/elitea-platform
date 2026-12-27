import { describe, expect, it } from 'vitest';

import { connectorStateLabel, humanizeKey } from './connectorRequestLabels';
import { toolkitCategoryLabel } from './toolkitCategoryLabel';

describe('readable labels for raw values', () => {
  it('says what a connector request state means, not the raw word', () => {
    expect(connectorStateLabel('submitted')).toBe('Waiting for a decision');
    expect(connectorStateLabel('approved')).toBe('Approved');
  });

  it('writes a toolkit category in words and a value it does not know in readable form', () => {
    expect(toolkitCategoryLabel('project_management')).toBe('Project management');
    expect(toolkitCategoryLabel('code_repositories')).toBe('Code repositories');
    expect(toolkitCategoryLabel('some_new_kind')).toBe('Some new kind');
    expect(humanizeKey('')).toBe('');
  });
});
