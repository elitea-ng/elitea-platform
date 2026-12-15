import { useState } from 'react';
import type { ReactNode } from 'react';

import { fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithProviders } from '../__tests__/testUtils';
import { isSkillValid } from '../lib/skillValidation';
import type { SkillWriteInput } from '../model/types';
import { SkillForm } from './SkillForm';

// #3697: the Instructions editor shows the SKILL.md header and keeps it in step
// with Name and Description. The stored Instructions stay header-free.
const seed: SkillWriteInput = { name: 'reviewer', description: 'Reviews code', instructions: 'Be careful.', tags: [] };

let latest: SkillWriteInput = seed;

function Harness({ initial }: { readonly initial: SkillWriteInput }): ReactNode {
  const [value, setValue] = useState(initial);
  latest = value;
  return (
    <SkillForm
      value={value}
      onChange={(next) => {
        latest = next;
        setValue(next);
      }}
    />
  );
}

const editor = (): HTMLTextAreaElement => screen.getByTestId<HTMLTextAreaElement>('skill-instructions-input');

describe('SkillForm SKILL.md header view', () => {
  it('shows the header built from Name and Description above the body, and stores the body alone', () => {
    renderWithProviders(<Harness initial={seed} />);
    expect(editor().value).toBe('---\nname: reviewer\ndescription: Reviews code\n---\n\nBe careful.');
    expect(latest.instructions).toBe('Be careful.');
  });

  it('shows an empty header on a new skill', () => {
    renderWithProviders(<Harness initial={{ name: '', description: '', instructions: '', tags: [] }} />);
    expect(editor().value).toContain("name: ''");
    expect(editor().value).toContain("description: ''");
  });

  it('updates the header when Name or Description is edited', async () => {
    const user = userEvent.setup();
    renderWithProviders(<Harness initial={seed} />);
    await user.clear(screen.getByTestId('skill-name-input'));
    await user.type(screen.getByTestId('skill-name-input'), 'x-hdr');
    expect(editor().value).toContain('name: x-hdr\n');
    await user.clear(screen.getByTestId('skill-description-input'));
    await user.type(screen.getByTestId('skill-description-input'), 'From: field');
    expect(editor().value).toContain('description: \'From: field\'\n');
    expect(latest.instructions).toBe('Be careful.');
  });

  it('updates Name and Description when the header is edited, and keeps the body header-free', () => {
    renderWithProviders(<Harness initial={seed} />);
    fireEvent.change(editor(), {
      target: { value: '---\nname: x-hdr\ndescription: From the header\n---\n\nNew body' },
    });
    expect(screen.getByTestId<HTMLInputElement>('skill-name-input').value).toBe('x-hdr');
    expect(screen.getByTestId<HTMLTextAreaElement>('skill-description-input').value).toBe('From the header');
    expect(latest).toEqual({ ...seed, name: 'x-hdr', description: 'From the header', instructions: 'New body' });
  });

  it('does not rewrite the text under the cursor while the header is typed', () => {
    renderWithProviders(<Harness initial={seed} />);
    // Quoting is how the view would write this name; the typed text must stay.
    const typed = '---\nname:    spaced-name\ndescription: Reviews code\n---\n\nBe careful.';
    fireEvent.change(editor(), { target: { value: typed } });
    expect(editor().value).toBe(typed);
    expect(latest.name).toBe('spaced-name');
  });

  it('refuses to save a header with broken YAML and names the problem', () => {
    renderWithProviders(<Harness initial={seed} />);
    fireEvent.change(editor(), { target: { value: '---\nname: [oops\ndescription: x\n---\n\nBody' } });
    expect(screen.getByText('The SKILL.md header is not valid YAML.')).toBeInTheDocument();
    expect(isSkillValid(latest)).toBe(false);
    // The fields keep their last good values.
    expect(screen.getByTestId<HTMLInputElement>('skill-name-input').value).toBe('reviewer');
    // Mending the header clears the error and saves again.
    fireEvent.change(editor(), { target: { value: '---\nname: mended\ndescription: x\n---\n\nBody' } });
    expect(screen.queryByText('The SKILL.md header is not valid YAML.')).not.toBeInTheDocument();
    expect(isSkillValid(latest)).toBe(true);
    expect(latest.name).toBe('mended');
  });

  it('refuses to save a header that is not closed', () => {
    renderWithProviders(<Harness initial={seed} />);
    fireEvent.change(editor(), { target: { value: '---\nname: open\ndescription: x\n\nBody' } });
    expect(screen.getByText('The SKILL.md header is not closed with ---.')).toBeInTheDocument();
    expect(isSkillValid(latest)).toBe(false);
  });

  it('shows the field error and refuses to save a header name that breaks the name rule', () => {
    renderWithProviders(<Harness initial={seed} />);
    const long = 'n'.repeat(129);
    fireEvent.change(editor(), { target: { value: `---\nname: ${long}\ndescription: x\n---\n\nBody` } });
    expect(screen.getByText('Name must be 128 characters or fewer.')).toBeInTheDocument();
    expect(isSkillValid(latest)).toBe(false);
    fireEvent.change(editor(), { target: { value: '---\ndescription: x\n---\n\nBody' } });
    expect(screen.getByText('Name is required.')).toBeInTheDocument();
    expect(isSkillValid(latest)).toBe(false);
  });

  it('keeps the form values when a whole SKILL.md is pasted, and offers the header', () => {
    const onChange = vi.fn();
    renderWithProviders(
      <SkillForm
        value={seed}
        onChange={onChange}
      />,
    );
    const doc = '---\nname: pasted-name\ndescription: Pasted\n---\n\n# Pasted body';
    fireEvent.paste(editor(), { clipboardData: { getData: () => doc } });
    fireEvent.change(editor(), { target: { value: doc } });
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({ name: 'reviewer', description: 'Reviews code', instructions: '# Pasted body' }),
    );
    expect(screen.getByTestId('skill-header-notice')).toBeInTheDocument();
  });

  it('lifts a header pasted above the editor header, leaving one header', () => {
    renderWithProviders(<Harness initial={seed} />);
    const own = '---\nname: reviewer\ndescription: Reviews code\n---\n\nBe careful.';
    const top = '---\nname: other\ndescription: Other\n---\n\n';
    fireEvent.paste(editor(), { clipboardData: { getData: () => top } });
    fireEvent.change(editor(), { target: { value: `${top}${own}` } });
    expect(latest.name).toBe('reviewer');
    expect(latest.instructions).not.toContain('---');
    expect(editor().value.match(/^---$/gm)).toHaveLength(2);
  });

  it('treats a value pasted into the name line as a header edit', () => {
    renderWithProviders(<Harness initial={seed} />);
    fireEvent.paste(editor(), { clipboardData: { getData: () => 'new-name' } });
    fireEvent.change(editor(), { target: { value: '---\nname: new-name\ndescription: Reviews code\n---\n\nBe careful.' } });
    expect(latest.name).toBe('new-name');
    expect(screen.queryByTestId('skill-header-notice')).not.toBeInTheDocument();
  });

  it('does not treat a stale paste as the next edit', () => {
    renderWithProviders(<Harness initial={seed} />);
    const doc = '---\nname: ghost\ndescription: Ghost\n---\n\nx';
    fireEvent.paste(editor(), { clipboardData: { getData: () => doc } });
    fireEvent.change(editor(), { target: { value: '---\nname: foo\ndescription: Reviews code\n---\n\nBe careful.' } });
    expect(latest.name).toBe('foo');
  });

  // Save takes any name up to 64 characters (entitylimits.CheckName) and Export
  // writes the name as is in the header (only file names are slugged), so the
  // header takes a free-form name and shows exactly what Export writes.
  it('takes a free-form header name, as the server saves and exports it', () => {
    renderWithProviders(<Harness initial={seed} />);
    fireEvent.change(editor(), { target: { value: '---\nname: My Reviewer\ndescription: Reviews code\n---\n\nBe careful.' } });
    expect(latest.name).toBe('My Reviewer');
    expect(isSkillValid(latest)).toBe(true);
  });

  it('keeps the version frontmatter when the body is typed in', () => {
    const withFrontmatter = { ...seed, frontmatter_json: { 'allowed-tools': ['Bash'] } };
    renderWithProviders(<Harness initial={withFrontmatter} />);
    fireEvent.change(editor(), { target: { value: `${editor().value} more` } });
    expect(latest.frontmatter_json).toEqual({ 'allowed-tools': ['Bash'] });
    expect(latest.instructions).toBe('Be careful. more');
  });

  it('does not mark Name and Description when only the body is typed', () => {
    renderWithProviders(<Harness initial={{ name: '', description: '', instructions: '', tags: [] }} />);
    fireEvent.change(editor(), { target: { value: `${editor().value}x` } });
    expect(screen.queryByText('Name is required.')).not.toBeInTheDocument();
  });

  it('accepts a body of the full limit: the header does not count against it', () => {
    const body = 'b'.repeat(50_000);
    renderWithProviders(<Harness initial={{ ...seed, instructions: body }} />);
    expect(editor()).not.toHaveAttribute('maxlength');
    expect(isSkillValid(latest)).toBe(true);
  });

  // A body typed over the whole editor (select all, type) leaves no header in
  // the text; once the editor loses focus, and so after Save, it shows one again.
  it('composes the header back around a header-less body when the editor loses focus', () => {
    renderWithProviders(<Harness initial={seed} />);
    fireEvent.change(editor(), { target: { value: 'Draft body only.' } });
    expect(editor().value).toBe('Draft body only.');
    expect(latest).toEqual({ ...seed, instructions: 'Draft body only.' });
    fireEvent.blur(editor());
    expect(editor().value).toBe('---\nname: reviewer\ndescription: Reviews code\n---\n\nDraft body only.');
    expect(latest.instructions).toBe('Draft body only.');
  });

  it('shows header and body at once when the form moves to another version', () => {
    const { rerender } = renderWithProviders(
      <SkillForm
        value={seed}
        onChange={vi.fn()}
      />,
    );
    rerender(
      <SkillForm
        value={{ ...seed, instructions: 'Other version body.' }}
        onChange={vi.fn()}
      />,
    );
    expect(editor().value).toBe('---\nname: reviewer\ndescription: Reviews code\n---\n\nOther version body.');
  });
});
