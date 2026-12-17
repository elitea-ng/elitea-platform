import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { remToPx, renderWithTheme } from '../lib/testTheme';
import { FormFields, FormFieldset, FormSection } from '.';

const step = (value: number) =>
  value === 0 ? '0px' : value === 1 ? 'var(--el-spacing)' : `calc(${value} * var(--el-spacing))`;

describe('FormSection', () => {
  it('renders a section named by its heading', () => {
    renderWithTheme(
      <FormSection
        title="Memory settings"
        data-testid="section"
      >
        <input aria-label="Recall budget" />
      </FormSection>,
    );
    const section = screen.getByRole('region', { name: 'Memory settings' });
    expect(section.tagName).toBe('SECTION');
    expect(section).toBe(screen.getByTestId('section'));
    const heading = within(section).getByRole('heading', { name: 'Memory settings' });
    expect(heading.tagName).toBe('H2');
    expect(section).toHaveAttribute('aria-labelledby', heading.id);
    expect(within(section).getByRole('textbox', { name: 'Recall budget' })).toBeInTheDocument();
  });

  it('takes the heading level it is given', () => {
    renderWithTheme(
      <FormSection
        title="Run caps"
        headingLevel={3}
      >
        <span />
      </FormSection>,
    );
    expect(screen.getByRole('heading', { name: 'Run caps', level: 3 })).toBeInTheDocument();
  });

  it('gives each section its own heading id', () => {
    renderWithTheme(
      <>
        <FormSection title="First">
          <span />
        </FormSection>
        <FormSection title="Second">
          <span />
        </FormSection>
      </>,
    );
    expect(screen.getByRole('region', { name: 'First' })).toBeInTheDocument();
    expect(screen.getByRole('region', { name: 'Second' })).toBeInTheDocument();
  });

  it('draws the description under the heading in the muted text colour', () => {
    renderWithTheme(
      <FormSection
        title="Memory settings"
        description="Saved with the version."
        data-testid="section"
      >
        <span data-testid="field" />
      </FormSection>,
    );
    const section = screen.getByTestId('section');
    const description = screen.getByText('Saved with the version.');
    expect(description.tagName).toBe('DIV');
    expect(Array.from(section.children)).toEqual([
      screen.getByRole('heading', { name: 'Memory settings' }),
      description,
      screen.getByTestId('field'),
    ]);
    expect(getComputedStyle(description).color).toBe('var(--el-palette-role-textMuted)');
  });

  it.each([null, undefined, false, ''])('draws no description element for %j', (description) => {
    renderWithTheme(
      <FormSection
        title="Memory settings"
        description={description}
        data-testid="section"
      >
        <span data-testid="field" />
      </FormSection>,
    );
    expect(screen.getByTestId('section').children).toHaveLength(2);
  });

  it('lays out its parts in a column with the agent settings spacing', () => {
    renderWithTheme(
      <FormSection
        title="Memory settings"
        data-testid="section"
      >
        <span />
      </FormSection>,
    );
    const style = getComputedStyle(screen.getByTestId('section'));
    expect(style.display).toBe('flex');
    expect(style.flexDirection).toBe('column');
    expect(style.gap).toBe(step(1.5));
    // jsdom turns the declared rem into px.
    expect(style.maxWidth).toBe(remToPx('48rem'));
    expect(style.marginBottom).toBe(step(3));
  });
});

describe('FormFields', () => {
  it('puts fields in columns of at least 14rem that wrap', () => {
    renderWithTheme(
      <FormFields data-testid="fields">
        <span />
        <span />
      </FormFields>,
    );
    const style = getComputedStyle(screen.getByTestId('fields'));
    expect(style.display).toBe('grid');
    expect(style.gridTemplateColumns).toBe('repeat(auto-fill, minmax(min(100%, 14rem), 1fr))');
    expect(style.gap).toBe(step(2));
  });
});

describe('FormFieldset', () => {
  it('names its group with a legend and draws no frame', () => {
    renderWithTheme(
      <FormFieldset
        legend="Quiet hours"
        data-testid="group"
      >
        <input aria-label="From" />
      </FormFieldset>,
    );
    const group = screen.getByRole('group', { name: 'Quiet hours' });
    expect(group.tagName).toBe('FIELDSET');
    expect(group).toBe(screen.getByTestId('group'));
    expect(group.firstElementChild?.tagName).toBe('LEGEND');
    const style = getComputedStyle(group);
    expect(style.borderTopWidth).toBe('0px');
    expect(style.paddingTop).toBe('0px');
    expect(style.marginTop).toBe('0px');
    expect(style.minWidth).toBe('0px');
    expect(style.display).toBe('flex');
    expect(style.flexDirection).toBe('column');
    expect(style.gap).toBe(step(1));
  });

  it('spaces the legend itself, since the group gap does not reach a rendered legend', () => {
    renderWithTheme(
      <FormFieldset legend="Quiet hours">
        <input aria-label="From" />
      </FormFieldset>,
    );
    const legend = getComputedStyle(screen.getByText('Quiet hours'));
    expect(legend.marginBottom).toBe(step(1));
    expect(legend.paddingLeft).toBe('0px');
    expect(legend.paddingRight).toBe('0px');
  });
});
