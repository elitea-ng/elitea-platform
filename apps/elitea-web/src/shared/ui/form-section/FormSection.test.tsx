import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { remToPx, renderWithTheme, spacingStep as step } from '../lib/testTheme';
import { FormFields, FormFieldset, FormSection } from '.';

describe('FormSection', () => {
  it('renders a section named by its heading', () => {
    renderWithTheme(
      <FormSection
        title="Memory settings"
        headingLevel={2}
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

  it.each([2, 3, 4] as const)('renders the heading at the level it is given (%i)', (level) => {
    renderWithTheme(
      <FormSection
        title="Run caps"
        headingLevel={level}
      >
        <span />
      </FormSection>,
    );
    expect(screen.getByRole('heading', { name: 'Run caps', level })).toBeInTheDocument();
  });

  it('has no default heading level: the caller states where the section sits', () => {
    renderWithTheme(
      // @ts-expect-error -- `headingLevel` is required, so a section under a tab cannot silently take the tab's level.
      <FormSection title="Run caps">
        <span />
      </FormSection>,
    );
    expect(screen.getByText('Run caps')).toBeInTheDocument();
  });

  it('gives each section its own heading id', () => {
    renderWithTheme(
      <>
        <FormSection
          title="First"
          headingLevel={2}
        >
          <span />
        </FormSection>
        <FormSection
          title="Second"
          headingLevel={2}
        >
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
        headingLevel={2}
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
        headingLevel={2}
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
        headingLevel={2}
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
  });

  it('sets no outer margin, so a parent with a gap does not get a doubled space', () => {
    renderWithTheme(
      <FormSection
        title="Memory settings"
        headingLevel={2}
        data-testid="section"
      >
        <span />
      </FormSection>,
    );
    const style = getComputedStyle(screen.getByTestId('section'));
    // jsdom 30 reports an unset margin as '0'; the pattern also takes '' and '0px', the forms other versions give.
    for (const side of [style.marginTop, style.marginRight, style.marginBottom, style.marginLeft]) {
      expect(side).toMatch(/^(0|0px)?$/);
    }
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
    // jsdom 30 resolves a plain rem length (see `remToPx`) but, today, not one inside a grid track list; the pattern
    // takes either form, so the test holds what the component declares, not how this jsdom version reports it.
    expect(style.gridTemplateColumns).toMatch(/^repeat\(auto-fill, minmax\(min\(100%, (14rem|224px)\), 1fr\)\)$/);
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
