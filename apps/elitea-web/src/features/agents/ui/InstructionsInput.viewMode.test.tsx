/**
 * Issue 3577: the agent Instructions field has a Preview / Edit switch (v1).
 * A new agent opens in Edit, a saved agent in Preview; Copy and Full screen
 * belong to Edit; text edited in Edit survives a trip through Preview.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';

import type { AgentDraftValues } from '../model/types';
import { renderWithProviders } from '../__tests__/testUtils';
import { CreateAgentForm } from './CreateAgentForm';
import { InstructionsInput } from './InstructionsInput';

installCodeMirrorTestPolyfills();

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

const values: AgentDraftValues = {
  name: 'My Agent',
  description: 'Does things',
  version_details: { id: '00000001-0000-4000-8001-000000000000', instructions: '# Rules\n\nBe **brief**.', variables: [] },
};

function editorContent(): HTMLElement | null {
  const content = document.querySelector('.cm-content');
  return content instanceof HTMLElement ? content : null;
}

describe('Instructions Preview / Edit (issue 3577)', () => {
  it('opens a new agent in Edit, with Copy and Full screen', () => {
    renderWithProviders(
      <CreateAgentForm
        values={values}
        onFieldChange={vi.fn()}
      />,
    );
    expect(screen.getByRole('button', { name: 'Preview mode' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Edit mode' })).toHaveAttribute('aria-pressed', 'true');
    expect(editorContent()).not.toBeNull();
    expect(screen.getByTestId('agent-instructions-copy-button')).toBeInTheDocument();
    expect(screen.getByTestId('agent-instructions-fullscreen-button')).toBeInTheDocument();
  });

  it('opens a saved agent in Preview, rendered as Markdown with no editor actions', () => {
    renderWithProviders(
      <CreateAgentForm
        values={values}
        onFieldChange={vi.fn()}
        instructions={{ initialViewMode: 'preview' }}
      />,
    );
    const preview = screen.getByTestId('agent-instructions-preview');
    expect(preview.querySelector('h1')).toHaveTextContent('Rules');
    expect(preview.querySelector('strong')).toHaveTextContent('brief');
    expect(editorContent()).toBeNull();
    expect(screen.queryByTestId('agent-instructions-copy-button')).not.toBeInTheDocument();
    expect(screen.queryByTestId('agent-instructions-fullscreen-button')).not.toBeInTheDocument();
  });

  it('shows a note in Preview when there are no instructions yet', () => {
    renderWithProviders(
      <InstructionsInput
        instructions=""
        onInstructionsChange={vi.fn()}
        initialViewMode="preview"
      />,
    );
    expect(screen.getByTestId('agent-instructions-preview')).toHaveTextContent('No instructions yet.');
  });

  it('keeps text typed in Edit through a switch to Preview and back', async () => {
    const user = userEvent.setup({ delay: null });
    const seen: string[] = [];
    function Stateful(): ReactNode {
      const [text, setText] = useState('Start');
      return (
        <InstructionsInput
          instructions={text}
          onInstructionsChange={(next) => {
            seen.push(next);
            setText(next);
          }}
          initialViewMode="preview"
        />
      );
    }
    renderWithProviders(<Stateful />);

    await user.click(screen.getByRole('button', { name: 'Edit mode' }));
    const content = editorContent();
    if (content === null) throw new Error('the Instructions editor is not rendered');
    await user.click(content);
    await user.keyboard('{End} here');
    await waitFor(() => expect(seen.at(-1)).toBe('Start here'));

    await user.click(screen.getByRole('button', { name: 'Preview mode' }));
    expect(screen.getByTestId('agent-instructions-preview')).toHaveTextContent('Start here');

    await user.click(screen.getByRole('button', { name: 'Edit mode' }));
    await waitFor(() => expect(editorContent()).toHaveTextContent('Start here'));
  });

  it('offers no switch on a pipeline, whose instructions are its YAML', () => {
    renderWithProviders(
      <InstructionsInput
        instructions="state: {}"
        onInstructionsChange={vi.fn()}
      />,
    );
    expect(screen.queryByRole('button', { name: 'Preview mode' })).not.toBeInTheDocument();
    expect(editorContent()).not.toBeNull();
  });

  it('copies the instructions and says so', async () => {
    const user = userEvent.setup({ delay: null });
    const writeText = vi.fn().mockResolvedValue(undefined);
    const original = Object.getOwnPropertyDescriptor(navigator, 'clipboard');
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    try {
      renderWithProviders(
        <InstructionsInput
          instructions="Be brief."
          onInstructionsChange={vi.fn()}
          initialViewMode="edit"
        />,
      );
      await user.click(screen.getByTestId('agent-instructions-copy-button'));
      expect(writeText).toHaveBeenCalledWith('Be brief.');
      expect(await screen.findByText('The instructions have been copied to the clipboard.')).toBeInTheDocument();
    } finally {
      if (original) Object.defineProperty(navigator, 'clipboard', original);
    }
  });
});
