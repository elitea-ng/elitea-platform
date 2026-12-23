import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ServicePageTemplate } from '..';

describe('ServicePageTemplate', () => {
  it('puts the message under the title, then the details and the actions', () => {
    const { container, getByRole } = renderWithTheme(
      <ServicePageTemplate
        testId="page"
        title="Page not found"
        message="It has moved."
        details={<ul />}
        actions={<button type="button">Go back</button>}
      />,
    );
    const parts = [
      getByRole('heading', { level: 1 }),
      container.querySelector('p'),
      getByRole('list'),
      getByRole('button'),
    ];
    const all = Array.from(container.querySelectorAll('*'));
    const places = parts.map((part) => (part === null ? -1 : all.indexOf(part)));
    expect(places).not.toContain(-1);
    expect(places).toEqual([...places].sort((a, b) => a - b));
    expect(parts[1]).toHaveTextContent('It has moved.');
  });

  it.each([undefined, null, false, ''])('draws no empty paragraph for the message %j', (message) => {
    const { container } = renderWithTheme(
      <ServicePageTemplate testId="page" title="Sign in to continue" message={message} />,
    );
    expect(container.querySelector('p')).toBeNull();
  });
});
