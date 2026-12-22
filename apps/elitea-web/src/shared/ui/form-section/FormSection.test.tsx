import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { remToPx, renderWithTheme, spacingStep as step } from '../lib/testTheme';
import { FormFields, FormFieldset, FormSection } from '.';

/** Runs a render with a fresh copy of the module (it reports each mistake once) and returns what it reported. */
async function reportsOf(render: (fresh: typeof import('.')) => void): Promise<string[]> {
  vi.resetModules();
  const fresh = await import('.');
  const error = vi.spyOn(console, 'error').mockImplementation(() => undefined);
  try {
    render(fresh);
    return error.mock.calls.map(([message]) => String(message)).filter((message) => message.startsWith('Form'));
  } finally {
    error.mockRestore();
  }
}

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

  it('has no default heading level for typed callers, and reports and still draws a heading for one that gives none', async () => {
    const reports = await reportsOf(({ FormSection: Fresh }) => {
      renderWithTheme(
        <>
          {/* @ts-expect-error -- `headingLevel` is required, so a section under a tab cannot silently take the tab's level. */}
          <Fresh title="Run caps">
            <span />
          </Fresh>
          {/* @ts-expect-error -- only 2, 3 and 4 are levels of a section. */}
          <Fresh title="Memory" headingLevel={5}>
            <span />
          </Fresh>
        </>,
      );
    });
    expect(reports).toEqual(['FormSection: give it a headingLevel of 2, 3 or 4; without one it takes 2.']);
    // A JavaScript caller or a cast: the section keeps a heading for its name, not a bare text element.
    expect(screen.getByRole('region', { name: 'Run caps' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Run caps', level: 2 })).toBeInTheDocument();
  });

  it.each([null, undefined, false, ''])('draws no empty heading for the title %j, and reports it', async (title) => {
    const reports = await reportsOf(({ FormSection: Fresh }) => {
      renderWithTheme(
        <Fresh
          title={title}
          headingLevel={3}
          data-testid="section"
        >
          <span />
        </Fresh>,
      );
    });
    expect(reports).toEqual(['FormSection: give it a title; without one the section has no heading and no name.']);
    expect(screen.queryByRole('heading')).toBeNull();
    expect(screen.getByTestId('section').children).toHaveLength(1);
    expect(screen.getByTestId('section')).not.toHaveAttribute('aria-labelledby');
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
    // The description also describes the section, so a screen reader reads it on arriving there.
    expect(screen.getByRole('region', { name: 'Memory settings' })).toHaveAccessibleDescription('Saved with the version.');
    expect(section).toHaveAttribute('aria-describedby', description.id);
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
    expect(screen.getByTestId('section')).not.toHaveAttribute('aria-describedby');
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
    // jsdom versions report an unset margin as '', '0' or '0px'; a margin the section wrote would read as a step or a length.
    for (const margin of [style.marginTop, style.marginRight, style.marginBottom, style.marginLeft]) {
      expect(margin).toMatch(/^(0|0px)?$/);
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

  it.each([null, undefined, false, ''])('draws no empty legend for %j, and reports it', async (legend) => {
    const reports = await reportsOf(({ FormFieldset: Fresh }) => {
      renderWithTheme(
        <Fresh
          legend={legend}
          data-testid="group"
        >
          <input aria-label="From" />
        </Fresh>,
      );
    });
    expect(reports).toEqual(['FormFieldset: give it a legend; without one the group has no name.']);
    expect(screen.getByTestId('group').querySelector('legend')).toBeNull();
  });
});
