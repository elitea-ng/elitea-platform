import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { IdText, ShortIds, shortenIds, shortId } from '.';

const GUID = '254d24d7-d582-43db-8eba-218657890e39';

describe('IdText', () => {
  it('shows the whole id by default', () => {
    const { getByText } = renderWithTheme(<IdText id={GUID} />);
    expect(getByText(GUID)).toBeInTheDocument();
  });

  it('shortens to 8 characters and an ellipsis, the full id stays the label', () => {
    const { getByText, getByLabelText } = renderWithTheme(<IdText id={GUID} short />);
    expect(getByText('254d24d7…')).toBeInTheDocument();
    expect(getByLabelText(GUID)).toBeInTheDocument();
  });

  it('shows the name and keeps the id in the label', () => {
    const { getByText, getByLabelText, queryByText } = renderWithTheme(<IdText id={GUID} name="Default Project" />);
    expect(getByText('Default Project')).toBeInTheDocument();
    expect(queryByText(GUID)).toBeNull();
    expect(getByLabelText(`Default Project (${GUID})`)).toBeInTheDocument();
  });

  it('has no copy button unless asked', () => {
    const { queryByRole } = renderWithTheme(<IdText id={GUID} />);
    expect(queryByRole('button')).toBeNull();
  });

  it('copies the full id', async () => {
    const onCopied = vi.fn();
    const user = userEvent.setup();
    const { getByRole } = renderWithTheme(<IdText id={GUID} short copy onCopied={onCopied} />);
    await user.click(getByRole('button', { name: `Copy ID ${GUID}` }));
    await vi.waitFor(() => expect(onCopied).toHaveBeenCalled());
    expect(await navigator.clipboard.readText()).toBe(GUID);
  });

  it('shortId keeps a short id whole', () => {
    expect(shortId('abc')).toBe('abc');
  });
});

describe('ShortIds', () => {
  it('shortens every id of a sentence and keeps the whole sentence as the tooltip', () => {
    const text = `Release ${GUID} compared with release ${GUID}`;
    const { getByTitle } = renderWithTheme(<ShortIds text={text} />);
    expect(getByTitle(text)).toHaveTextContent('Release 254d24d7… compared with release 254d24d7…');
  });

  it('leaves a text without an id as it is', () => {
    expect(shortenIds('Release 3 of Triage')).toBe('Release 3 of Triage');
  });
});
