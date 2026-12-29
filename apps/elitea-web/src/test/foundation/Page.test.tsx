import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import ButtonBase from '@mui/material/ButtonBase';

import { COLOR_SCHEME_ATTRIBUTE, FONT_FACE_STYLE_ATTRIBUTE } from '@/shared/brand';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { BrandPage, cellSelector, ElementPage, Example, Schemes, StateGrid, VariableValue } from './Page';

const halves = (container: HTMLElement, scheme: string): Element[] =>
  Array.from(container.querySelectorAll(`[${COLOR_SCHEME_ATTRIBUTE}="${scheme}"]`));

describe('foundation page frame', () => {
  it('titles the page with a level one heading and names the component of an element page', () => {
    renderWithTheme(
      <ElementPage title="Button" component="BaseBtn" about="Starts an action.">
        <p>content</p>
      </ElementPage>,
    );
    expect(screen.getByRole('heading', { level: 1, name: 'Button' })).toBeInTheDocument();
    expect(screen.getByText('BaseBtn').tagName).toBe('CODE');
    expect(screen.getByText('content')).toBeInTheDocument();
  });

  it('draws each block once in light and once in dark, and names the themes only above the first', () => {
    const { container } = renderWithTheme(
      <Schemes>
        <Example label="First">
          <span>one</span>
        </Example>
        <Example label="Second">
          <span>two</span>
        </Example>
      </Schemes>,
    );
    expect(halves(container, 'light')).toHaveLength(2);
    expect(halves(container, 'dark')).toHaveLength(2);
    expect(screen.getAllByText('one')).toHaveLength(2);
    expect(screen.getAllByText('Light theme')).toHaveLength(1);
    expect(screen.getAllByText('Dark theme')).toHaveLength(1);
    expect(screen.queryByRole('navigation')).toBeNull();
  });

  it('paints each half with the background and text roles of its scheme', () => {
    const { container } = renderWithTheme(
      <Schemes>
        <span>one</span>
      </Schemes>,
    );
    for (const half of [...halves(container, 'light'), ...halves(container, 'dark')]) {
      expect(half).toHaveStyle({
        backgroundColor: 'var(--el-palette-role-bg)',
        color: 'var(--el-palette-role-text)',
      });
    }
  });

  it('takes its samples out of the Tab order, also one drawn later', async () => {
    const { container } = renderWithTheme(
      <Schemes>
        <button type="button">first</button>
      </Schemes>,
    );
    for (const button of container.querySelectorAll('button')) expect(button.tabIndex).toBe(-1);
    const late = document.createElement('button');
    halves(container, 'dark')[0]?.append(late);
    await waitFor(() => expect(late.tabIndex).toBe(-1));
    late.remove();
  });

  it('keeps a button out of the Tab order when it turns on later', async () => {
    const sample = (disabled: boolean) => (
      <Schemes>
        <ButtonBase disabled={disabled}>Delete</ButtonBase>
      </Schemes>
    );
    const { rerender } = renderWithTheme(sample(true));
    rerender(sample(false));
    for (const button of screen.getAllByRole('button', { name: 'Delete' })) {
      expect(button).toBeEnabled();
      await waitFor(() => expect(button.tabIndex).toBe(-1));
    }
  });

  it('keeps a layout child whole that holds examples', () => {
    const { container } = renderWithTheme(
      <Schemes>
        <div data-layout>
          <Example label="First">a</Example>
          <Example label="Second">b</Example>
        </div>
      </Schemes>,
    );
    expect(container.querySelectorAll('[data-layout]')).toHaveLength(2);
  });

  it('keeps two blocks with the same label apart', () => {
    renderWithTheme(
      <Schemes>
        <Example label="Same">one</Example>
        <Example label="Same">two</Example>
      </Schemes>,
    );
    expect(screen.getAllByText('one')).toHaveLength(2);
    expect(screen.getAllByText('two')).toHaveLength(2);
  });

  it('starts with links to the blocks from four named blocks', () => {
    renderWithTheme(
      <Schemes>
        {['A', 'B', 'C', 'D'].map((label) => (
          <Example key={label} label={label}>
            {label.toLowerCase()}
          </Example>
        ))}
      </Schemes>,
    );
    const contents = screen.getByRole('navigation', { name: 'Blocks of the page' });
    expect(
      within(contents)
        .getAllByRole('link')
        .map((link) => link.getAttribute('href')),
    ).toEqual(['#block-0', '#block-1', '#block-2', '#block-3']);
  });

  it('gives each cell of a state grid its row and state', () => {
    const { container } = renderWithTheme(
      <StateGrid
        states={['default', 'disabled']}
        rows={[
          {
            label: 'small',
            cell: (state) => <button type="button" aria-label="Save" disabled={state === 'disabled'} />,
          },
        ]}
      />,
    );
    const cell = container.querySelector(cellSelector('small', 'disabled'));
    expect(cell?.querySelector('button')).toBeDisabled();
    expect(container.querySelectorAll(cellSelector('small'))).toHaveLength(2);
  });

  it('puts the states down and the variants across when it is transposed', () => {
    const { container } = renderWithTheme(
      <StateGrid
        transpose
        states={['default', 'disabled']}
        rows={['small', 'large'].map((label) => ({ label, cell: (state) => `${label} ${state}` }))}
      />,
    );
    expect(Array.from(container.querySelectorAll('[data-state]'), (cell) => cell.textContent)).toEqual([
      'small default',
      'large default',
      'small disabled',
      'large disabled',
    ]);
  });

  it('draws a state on the element the row names, not on the first control', () => {
    renderWithTheme(
      <StateGrid
        states={['hover', 'keyboard focus']}
        rows={[
          {
            label: 'panel',
            target: '[aria-label="Close"]',
            cell: () => (
              <>
                <button type="button">Refresh</button>
                <button type="button" aria-label="Close" />
              </>
            ),
          },
        ]}
      />,
    );
    const [hovered, focused] = screen.getAllByRole('button', { name: 'Close' });
    expect(hovered).toHaveAttribute('data-drawn-hover');
    expect(focused).toHaveAttribute('data-drawn-focus');
    for (const refresh of screen.getAllByRole('button', { name: 'Refresh' })) {
      expect(refresh).not.toHaveAttribute('data-drawn-hover');
      expect(refresh).not.toHaveAttribute('data-drawn-focus');
    }
  });

  it('draws no hover and no press on a disabled control', () => {
    renderWithTheme(
      <StateGrid
        states={['hover', 'pressed']}
        rows={[{ label: 'off', cell: (state) => <button type="button" disabled aria-label={state} /> }]}
      />,
    );
    expect(screen.getByRole('button', { name: 'hover' })).not.toHaveAttribute('data-drawn-hover');
    expect(screen.getByRole('button', { name: 'pressed' })).not.toHaveAttribute('data-drawn-active');
  });

  it('declares the brand fonts while the page is shown, and removes them when it closes', () => {
    const fontRules = () => document.head.querySelectorAll(`style[${FONT_FACE_STYLE_ATTRIBUTE}]`);
    const { unmount } = renderWithTheme(
      <BrandPage title="Typography" lead="lead">
        text
      </BrandPage>,
    );
    expect(fontRules()).toHaveLength(1);
    expect(fontRules()[0]?.textContent).toContain('@font-face');
    unmount();
    expect(fontRules()).toHaveLength(0);
  });

  it('says so when a variable is not in the theme', () => {
    renderWithTheme(
      <BrandPage title="Colours" lead="lead">
        <VariableValue name="--nothing-here" />
      </BrandPage>,
    );
    expect(screen.getByText('not in the theme')).toBeInTheDocument();
  });
});
