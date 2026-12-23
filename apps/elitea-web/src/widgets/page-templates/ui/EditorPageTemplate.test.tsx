import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { EditorPageTemplate, type EditorPageTemplateProps } from '..';

const TABS = {
  items: [
    { value: 'configuration', label: 'Configuration' },
    { value: 'indexes', label: 'Indexes' },
  ],
  selectedIndex: 1,
};

describe('EditorPageTemplate', () => {
  it('puts the zones in the order of an editor', () => {
    const { container } = renderWithTheme(
      <EditorPageTemplate actions={<p>Save.</p>} notices={<p>Notice.</p>} testPane={<p>Chat.</p>} overlays={<p>Dialog.</p>}>
        <p>Form.</p>
      </EditorPageTemplate>,
    );
    expect(container.textContent).toBe('Save.Notice.Form.Chat.Dialog.');
  });

  it('makes the body the panel of the selected tab', () => {
    renderWithTheme(
      <EditorPageTemplate tabs={TABS}>
        <p>Form</p>
      </EditorPageTemplate>,
    );
    expect(screen.getByRole('tabpanel', { name: 'Indexes' })).toHaveTextContent('Form');
  });

  it('keeps the form, with its unsaved text and focus, when the test pane comes, changes its size and goes', async () => {
    const page = (props: Partial<EditorPageTemplateProps>) => (
      <EditorPageTemplate {...props}>
        <input aria-label="Name" />
      </EditorPageTemplate>
    );
    const { rerender } = renderWithTheme(page({}));
    const name = screen.getByRole('textbox', { name: 'Name' });
    await userEvent.type(name, 'Draft');

    for (const props of [{ testPane: <p>Chat</p> }, { testPane: <p>Chat</p>, testPaneSize: 'wide' as const }, { notices: <p>Not saved</p> }, {}]) {
      rerender(page(props));
      expect(screen.getByRole('textbox', { name: 'Name' })).toBe(name);
      expect(name).toHaveValue('Draft');
      expect(name).toHaveFocus();
    }
  });

  it.each([undefined, null, false, ''])('leaves no empty zone for actions, notices and a test pane that are %j', (nothing) => {
    const { container } = renderWithTheme(
      <EditorPageTemplate actions={nothing} notices={nothing} testPane={nothing}>
        <p>Not found</p>
      </EditorPageTemplate>,
    );
    const page = container.firstElementChild;
    expect(page?.children).toHaveLength(1);
    expect(page?.firstElementChild?.children).toHaveLength(1);
    expect(screen.queryByTestId('page-toolbar')).toBeNull();
  });
});
