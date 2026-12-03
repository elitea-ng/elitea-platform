import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithProviders } from '../__tests__/testUtils';
import type { SkillWriteInput } from '../model/types';
import { SkillSettingsSection } from './SkillSettingsSection';

describe('SkillSettingsSection', () => {
  it('toggles Agent Skills spec switches, edits metadata fields, and shows preserved custom keys', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn<(next: SkillWriteInput) => void>();
    const value: SkillWriteInput = {
      name: 'demo-skill',
      description: 'Desc',
      instructions: 'Body',
      tags: ['review'],
      frontmatter_json: {
        'argument-hint': '<branch>',
        license: 'MIT',
      },
      run_settings: { ignore_project_context: false },
    };

    renderWithProviders(
      <SkillSettingsSection
        value={value}
        onChange={onChange}
        unusedFrontmatterKeys={['custom-ext']}
      />,
    );

    await user.click(screen.getByRole('button', { name: /Agent Skills spec & run settings/i }));

    expect(screen.getByTestId('skill-argument-hint-input')).toHaveValue('<branch>');
    expect(screen.getByTestId('skill-license-input')).toHaveValue('MIT');
    expect(screen.getByText('custom-ext')).toBeInTheDocument();

    await user.click(screen.getByTestId('skill-disable-model-invocation-switch'));
    expect(onChange.mock.calls[0]?.[0]?.frontmatter_json).toEqual(
      expect.objectContaining({ 'disable-model-invocation': true }),
    );

    await user.click(screen.getByTestId('skill-ignore-project-context-switch'));
    expect(onChange.mock.calls[1]?.[0]?.run_settings).toEqual(
      expect.objectContaining({ ignore_project_context: true }),
    );
  });
});
