/**
 * The Publish wizard's FAIL guard (#2032): pressing Publish on a failed
 * validation must say why on screen, not do nothing.
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { NormalizedPublishValidation } from '../lib/publishValidation';
import { PublishVersionDialog } from '../ui/PublishVersionDialog';
import { renderWithProviders } from './testUtils';

const FAILED: NormalizedPublishValidation = {
  status: 'FAIL',
  criticalIssues: [{ id: 'c1', text: 'The model has no provider.' }],
  warnings: [],
  recommendations: [],
};

describe('PublishVersionDialog on a failed validation', () => {
  it('shows the failure reason when Publish is pressed, and publishes nothing', async () => {
    const onPublish = vi.fn();
    renderWithProviders(
      <PublishVersionDialog
        open
        validation={FAILED}
        isValidating={false}
        isPublishing={false}
        error={undefined}
        onClose={vi.fn()}
        onValidate={vi.fn()}
        onPublish={onPublish}
      />,
    );
    expect(screen.queryByTestId('publish-blocked-reason')).toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Publish' }));
    expect(onPublish).not.toHaveBeenCalled();
    expect(screen.getByTestId('publish-blocked-reason')).toHaveTextContent('The model has no provider.');
  });

  // #3755: the finding names the agent or sub-agent and the model it is about.
  it('names the sub-agent and the model in the report and in the blocked reason', async () => {
    const validation: NormalizedPublishValidation = {
      status: 'FAIL',
      criticalIssues: [{ id: 'c1', text: 'model is not shared', context: 'sub-agent: Planner (v2), model: gpt-4o' }],
      warnings: [],
      recommendations: [],
    };
    renderWithProviders(
      <PublishVersionDialog
        open
        validation={validation}
        isValidating={false}
        isPublishing={false}
        error={undefined}
        onClose={vi.fn()}
        onValidate={vi.fn()}
        onPublish={vi.fn()}
      />,
    );
    expect(screen.getByText('sub-agent: Planner (v2), model: gpt-4o')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Publish' }));
    expect(screen.getByTestId('publish-blocked-reason')).toHaveTextContent(
      'sub-agent: Planner (v2), model: gpt-4o: model is not shared',
    );
  });
});
