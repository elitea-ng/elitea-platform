import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';

import { renderWithProviders } from '../__tests__/testUtils';
import type { AgentDraftValues } from '../model/types';

import { CreateAgentForm } from './CreateAgentForm';

installCodeMirrorTestPolyfills();

const values: AgentDraftValues = {
  id: '00000042-0000-4000-8001-000000000000',
  name: 'Orchestrator',
  description: 'Delegates work',
  version_details: { id: '00000001-0000-4000-8001-000000000000', instructions: '', variables: [] },
};

function editorContent(container: HTMLElement): HTMLElement {
  const content = container.querySelector('.cm-content');
  if (!(content instanceof HTMLElement)) throw new Error('CodeMirror content element not found');
  return content;
}

// Issue 3423: the form hands the Instructions field the version's attached
// tools, so "/" lists them. It used to pass none, and the list never opened.
describe('CreateAgentForm — Instructions "/" mentions', () => {
  it('lists the attached agent and pipeline and inserts the chosen one', async () => {
    const user = userEvent.setup();
    const onFieldChange = vi.fn();
    const { container } = renderWithProviders(
      <CreateAgentForm
        values={values}
        onFieldChange={onFieldChange}
        instructions={{
          versionId: '00000001-0000-4000-8001-000000000000',
          tools: [
            { id: '00000005-0000-4000-8001-000000000000', tool_id: '00000005-0000-4000-8001-000000000000', type: 'application', name: 'Planner', config: { application_id: '00000003-0000-4000-8001-000000000000', application_version_id: '00000004-0000-4000-8001-000000000000' } },
            { id: '00000006-0000-4000-8001-000000000000', tool_id: '00000006-0000-4000-8001-000000000000', type: 'application', name: 'Summarizer', config: { application_id: '00000007-0000-4000-8001-000000000000', application_version_id: '00000008-0000-4000-8001-000000000000' } },
          ],
        }}
      />,
    );

    await user.click(editorContent(container));
    await user.keyboard('/');

    expect(await screen.findByText('Mention toolkit, mcp, agent or pipeline')).toBeInTheDocument();
    expect(screen.getByText('Planner')).toBeInTheDocument();
    await user.click(screen.getByText('Summarizer'));

    await vi.waitFor(() => {
      expect(onFieldChange).toHaveBeenCalledWith('version_details.instructions', '/Summarizer ');
    });
  });
});
