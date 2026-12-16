import { useState } from 'react';

import userEvent from '@testing-library/user-event';
import { fireEvent } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { SecretField } from '.';

/** A made-up PEM shape: armour lines around a short body. Not a key. */
const PEM = ['-----BEGIN RSA PRIVATE KEY-----', 'QUJDREVGR0hJSktMTU5PUA==', 'UVJTVFVWV1hZWg==', '-----END RSA PRIVATE KEY-----'].join('\n');

/** A controlled host, as the credential form is: the field shows what onChange stored. */
function Host({ onChange }: { readonly onChange: (value: string) => void }) {
  const [value, setValue] = useState('');
  return (
    <SecretField
      entry={{ multiline: true }}
      value={value}
      onChange={(next) => {
        setValue(next);
        onChange(next);
      }}
      label="App private key"
    />
  );
}

/**
 * #3900: the GitHub App key is a multi-line `.pem`. A single-line password
 * input drops a paste's line breaks, so the stored key could never be read.
 */
describe('SecretField — multiline (PEM material)', () => {
  it('renders a textarea, not a single-line password input', () => {
    const { getByLabelText } = renderWithTheme(
      <SecretField
        entry={{ multiline: true }}
        value=""
        onChange={() => {}}
        label="App private key"
      />,
    );
    const field = getByLabelText('App private key', { exact: false });
    expect(field.tagName).toBe('TEXTAREA');
    expect(field).not.toHaveAttribute('type', 'password');
  });

  it('keeps the line breaks of a pasted .pem', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByLabelText } = renderWithTheme(<Host onChange={onChange} />);
    const field = getByLabelText('App private key', { exact: false });

    await user.click(field);
    await user.paste(PEM);

    expect(onChange).toHaveBeenLastCalledWith(PEM);
    expect(field).toHaveValue(PEM);
  });

  it('keeps line breaks typed with Enter', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByLabelText } = renderWithTheme(<Host onChange={onChange} />);

    await user.type(getByLabelText('App private key', { exact: false }), 'ab{Enter}cd');

    expect(onChange).toHaveBeenLastCalledWith('ab\ncd');
  });

  it('turns CRLF into LF and still strips other control characters', () => {
    const onChange = vi.fn();
    const { getByLabelText } = renderWithTheme(
      <SecretField
        entry={{ multiline: true }}
        value=""
        onChange={onChange}
        label="App private key"
      />,
    );
    fireEvent.change(getByLabelText('App private key', { exact: false }), { target: { value: 'a\r\nb\x07\tc\rd' } });
    expect(onChange).toHaveBeenCalledWith('a\nbc\nd');
  });

  it('is masked until revealed, and refuses copy while masked', async () => {
    const user = userEvent.setup();
    const onReveal = vi.fn();
    const { getByLabelText, getByRole } = renderWithTheme(
      <SecretField
        entry={{ multiline: true }}
        value={PEM}
        onChange={() => {}}
        onReveal={onReveal}
        label="App private key"
      />,
    );
    const field = getByLabelText('App private key', { exact: false });
    expect(field).toHaveAttribute('data-masked', 'true');
    expect(fireEvent.copy(field)).toBe(false);
    expect(fireEvent.cut(field)).toBe(false);
    expect(fireEvent.dragStart(field)).toBe(false);

    await user.click(getByRole('button', { name: 'Show value' }));

    expect(onReveal).toHaveBeenCalledTimes(1);
    expect(field).toHaveAttribute('data-masked', 'false');
    expect(fireEvent.copy(field)).toBe(true);
    expect(field).toHaveValue(PEM);
  });

  it('leaves the single-line field as it was', () => {
    const onChange = vi.fn();
    const { getByLabelText } = renderWithTheme(
      <SecretField
        value=""
        onChange={onChange}
        label="API key"
      />,
    );
    const field = getByLabelText('API key', { exact: false });
    expect(field.tagName).toBe('INPUT');
    expect(field).toHaveAttribute('type', 'password');
    expect(field).not.toHaveAttribute('data-masked');
    fireEvent.change(field, { target: { value: 'sk-\nlive' } });
    expect(onChange).toHaveBeenCalledWith('sk-live');
  });
});
