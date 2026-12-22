import { fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../test/setup';
import { renderWithProviders } from '../__tests__/testUtils';
import { SkillForm } from './SkillForm';

/** A paste: React sees the paste event, then the input event with the new text. */
function pasteIntoEditor(text: string): void {
  const input = screen.getByTestId('skill-instructions-input');
  fireEvent.paste(input, { clipboardData: { getData: () => text } });
  fireEvent.change(input, { target: { value: text } });
}

const value = {
  name: 'Reviewer',
  description: 'Reviews code',
  instructions: '# Review\nBe careful.',
  tags: ['quality'],
};

describe('SkillForm', () => {
  it('renders all fields and reports edits', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    renderWithProviders(
      <SkillForm
        value={value}
        onChange={onChange}
      />,
    );
    await user.clear(screen.getByTestId('skill-name-input'));
    await user.type(screen.getByTestId('skill-name-input'), 'New');
    expect(onChange).toHaveBeenCalled();
    expect(screen.getByText('quality')).toBeInTheDocument();
  });

  // #2101: the old comma-joined text field parsed the comma away as it was
  // typed and had no Enter handler, so no tag could be added.
  // #4373: the name is free text; the form says what an export will call it, and refuses only a name no export name can be made from.
  it('shows the export name under Name, and refuses a name without one as it is typed', () => {
    const { rerender } = renderWithProviders(<SkillForm value={{ ...value, name: 'QA5 Bad_Name!' }} onChange={vi.fn()} />);
    expect(screen.getByText(/Export name: qa5-bad-name\. The name you typed is kept/)).toBeInTheDocument();
    expect(screen.getByTestId('skill-name-input')).toHaveAttribute('aria-invalid', 'false');

    rerender(<SkillForm value={{ ...value, name: 'release-notes' }} onChange={vi.fn()} />);
    expect(screen.getByText('Export name: release-notes')).toBeInTheDocument();

    rerender(<SkillForm value={{ ...value, name: 'Мій скіл' }} onChange={vi.fn()} />);
    expect(screen.getByText(/needs at least one letter A-Z or digit/)).toBeInTheDocument();
    expect(screen.getByTestId('skill-name-input')).toHaveAttribute('aria-invalid', 'true');

    rerender(<SkillForm value={{ ...value, name: 'Мій скіл' }} savedName="Мій скіл" onChange={vi.fn()} />);
    expect(screen.queryByText(/needs at least one letter A-Z or digit/)).toBeNull();
  });

  it('adds a tag on Enter and on a comma', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    renderWithProviders(
      <SkillForm
        value={value}
        onChange={onChange}
      />,
    );
    await user.type(screen.getByTestId('skill-tags-input'), 'review{Enter}');
    expect(onChange).toHaveBeenLastCalledWith({ ...value, tags: ['quality', 'review'] });
    await user.type(screen.getByTestId('skill-tags-input'), 'ops,');
    expect(onChange).toHaveBeenLastCalledWith({ ...value, tags: ['quality', 'ops'] });
  });

  it('switches between Markdown edit and preview', async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <SkillForm
        value={value}
        onChange={vi.fn()}
      />,
    );
    await user.click(screen.getByRole('button', { name: 'Preview' }));
    expect(screen.getByTestId('skill-instructions-preview')).toHaveTextContent('Review');
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    expect(screen.getByTestId('skill-instructions-input')).toBeInTheDocument();
  });

  it('shows validation feedback, and disables the icon control when there is no version to bind to', () => {
    renderWithProviders(
      <SkillForm
        value={{ name: '', description: '', instructions: '', tags: [] }}
        onChange={vi.fn()}
        showErrors
      />,
    );
    expect(screen.getAllByText(/required/i)).toHaveLength(3);
    // No `icon` prop — a skill being created has no version id, so the bind
    // would have nowhere to land. It is disabled for that reason, not because
    // the feature is missing.
    expect(screen.getByRole('button', { name: 'Icon' })).toBeDisabled();
  });

  it('enables the icon control and opens the picker once a version exists', async () => {
    const user = userEvent.setup();
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(
      http.get('/api/v2/elitea_core/default_icons/prompt_lib/7', () => HttpResponse.json([])),
      http.get('/api/v2/elitea_core/upload_skill_icon/prompt_lib/7', () =>
        HttpResponse.json({ rows: [{ name: 'skill_a.png', url: '/icons/7/skill_a.png' }], total: 1 }),
      ),
    );
    const onIconChange = vi.fn();
    renderWithProviders(
      <SkillForm
        value={value}
        onChange={vi.fn()}
        icon={{ projectId: '7', versionId: '42', iconMeta: null, onIconChange }}
      />,
    );

    const button = screen.getByTestId('skill-icon-button');
    expect(button).toBeEnabled();
    await user.click(button);

    // The gallery must actually show the uploaded icon: an empty "Uploaded"
    // section is what a mis-unwrapped {rows,total} body renders, with a 200 in
    // the network tab and nothing in the console.
    const tile = await screen.findByAltText('skill_a.png');
    await user.click(tile);
    expect(onIconChange).toHaveBeenCalledWith({ name: 'skill_a.png', url: '/icons/7/skill_a.png' });
  });

  it('offers AI generation only when the caller supplies it', async () => {
    const user = userEvent.setup();
    const onGenerate = vi.fn();
    const { rerender } = renderWithProviders(
      <SkillForm
        value={value}
        onChange={vi.fn()}
        onGenerate={onGenerate}
      />,
    );
    await user.click(screen.getByRole('button', { name: 'Generate with AI' }));
    expect(onGenerate).toHaveBeenCalledOnce();
    rerender(
      <SkillForm
        value={value}
        onChange={vi.fn()}
      />,
    );
    expect(screen.queryByRole('button', { name: 'Generate with AI' })).not.toBeInTheDocument();
  });

  // issue 3398: the editor named no publish minimum, so a short description
  // saved and then failed at Publish.
  it('shows the publish minimums as a live hint, and drops each hint once its field meets it', () => {
    const short = { ...value, description: 'Reviews code.', instructions: 'Be careful.' };
    const { rerender } = renderWithProviders(
      <SkillForm
        value={short}
        onChange={vi.fn()}
      />,
    );
    expect(screen.getByTestId('skill-description-publish-minimum')).toHaveTextContent(
      'At least 50 characters to publish (currently 13).',
    );
    expect(screen.getByTestId('skill-instructions-publish-minimum')).toHaveTextContent(
      'At least 100 characters to publish (currently 11).',
    );
    // A hint, not an error: nothing is marked invalid.
    expect(screen.getByTestId('skill-description-input')).not.toHaveAttribute('aria-invalid', 'true');

    rerender(
      <SkillForm
        value={{ ...short, description: 'd'.repeat(50), instructions: 'i'.repeat(100) }}
        onChange={vi.fn()}
      />,
    );
    expect(screen.queryByTestId('skill-description-publish-minimum')).not.toBeInTheDocument();
    expect(screen.queryByTestId('skill-instructions-publish-minimum')).not.toBeInTheDocument();
    // A read-only form shows no hint: the reader cannot act on it.
    rerender(
      <SkillForm
        value={short}
        onChange={vi.fn()}
        disabled
      />,
    );
    expect(screen.queryByTestId('skill-description-publish-minimum')).not.toBeInTheDocument();
    expect(screen.queryByTestId('skill-instructions-publish-minimum')).not.toBeInTheDocument();
  });

  // #3698-#3699: a whole SKILL.md pasted into Instructions.
  describe('pasted SKILL.md header', () => {
    const pasted = [
      '---',
      'name: pasted-skill-example',
      'description: Skill pasted from a full SKILL.md file',
      'license: MIT',
      'version: 1.0.0',
      '---',
      '',
      '# Pasted body',
      '- one',
    ].join('\n');
    const empty = { name: '', description: '', instructions: '', tags: [] };

    it('fills empty Name and Description and keeps only the body in Instructions', () => {
      const onChange = vi.fn();
      renderWithProviders(
        <SkillForm
          value={empty}
          onChange={onChange}
        />,
      );
      pasteIntoEditor(pasted);
      expect(onChange).toHaveBeenLastCalledWith({
        name: 'pasted-skill-example',
        description: 'Skill pasted from a full SKILL.md file',
        instructions: '# Pasted body\n- one',
        tags: [],
        frontmatter_json: { license: 'MIT', version: '1.0.0' },
      });
      expect(screen.queryByTestId('skill-header-notice')).not.toBeInTheDocument();
    });

    it('keeps a typed Name and Description and offers the header values', async () => {
      const user = userEvent.setup();
      const onChange = vi.fn();
      const typed = { ...empty, name: 'typed-name', description: 'Typed description' };
      renderWithProviders(
        <SkillForm
          value={typed}
          onChange={onChange}
        />,
      );
      pasteIntoEditor(pasted);
      expect(onChange).toHaveBeenLastCalledWith(
        expect.objectContaining({ name: 'typed-name', description: 'Typed description', instructions: '# Pasted body\n- one' }),
      );
      expect(screen.getByTestId('skill-header-notice')).toBeInTheDocument();
      await user.click(screen.getByTestId('skill-header-apply'));
      expect(onChange).toHaveBeenLastCalledWith({
        ...typed,
        name: 'pasted-skill-example',
        description: 'Skill pasted from a full SKILL.md file',
      });
      expect(screen.queryByTestId('skill-header-notice')).not.toBeInTheDocument();
    });

    it('drops the offer once the field is edited after the paste', () => {
      const onChange = vi.fn();
      const typed = { ...empty, name: 'typed-name' };
      const { rerender } = renderWithProviders(
        <SkillForm
          value={typed}
          onChange={onChange}
        />,
      );
      pasteIntoEditor(pasted);
      expect(screen.getByTestId('skill-header-notice')).toBeInTheDocument();
      rerender(
        <SkillForm
          value={{ ...typed, name: 'final-name' }}
          onChange={onChange}
        />,
      );
      expect(screen.queryByTestId('skill-header-notice')).not.toBeInTheDocument();
    });

    it('leaves Markdown that only opens with a rule alone', () => {
      const onChange = vi.fn();
      renderWithProviders(
        <SkillForm
          value={empty}
          onChange={onChange}
        />,
      );
      const rule = '---\nIntro paragraph\n---\nBody';
      pasteIntoEditor(rule);
      expect(onChange).toHaveBeenLastCalledWith({ ...empty, instructions: rule });
    });

    it('previews only the body of Instructions that start with a header', async () => {
      const user = userEvent.setup();
      renderWithProviders(
        <SkillForm
          value={{ ...empty, instructions: pasted }}
          onChange={vi.fn()}
        />,
      );
      await user.click(screen.getByRole('button', { name: 'Preview' }));
      const preview = screen.getByTestId('skill-instructions-preview');
      expect(preview).toHaveTextContent('Pasted body');
      expect(preview).not.toHaveTextContent('pasted-skill-example');
      expect(preview).not.toHaveTextContent('license');
      expect(preview.querySelector('hr')).toBeNull();
    });
  });
});
