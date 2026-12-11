import Typography from '@mui/material/Typography';
import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { EntityEmptyState } from '../EntityCardList';
import { UnavailableIcon } from '../icons/unavailable-icon';
import { renderWithTheme, remToPx } from '../lib/testTheme';
import { EmptyState, type EmptyStateArt } from '.';

const step = (value: number) => (value === 1 ? 'var(--el-spacing)' : `calc(${value} * var(--el-spacing))`);

describe('EmptyState', () => {
  it.each([
    ['applications', 170, 171],
    ['skills', 165, 171],
    ['credentials', 165, 171],
  ] as const)('renders the decorative %s pair in whole-pixel boxes', (art, lightHeight, darkHeight) => {
    renderWithTheme(<EmptyState size="page" art={art} title="Nothing yet" data-testid="empty" />);
    const root = screen.getByTestId('empty');
    const images = Array.from(root.querySelectorAll('img'));
    expect(images).toHaveLength(2);
    images.forEach((image, index) => {
      const height = index === 0 ? lightHeight : darkHeight;
      expect(image).toHaveAttribute('src', expect.stringContaining(`${art}-${index === 0 ? 'light' : 'dark'}.webp`));
      expect(image).toHaveAttribute('alt', '');
      expect(image).not.toHaveAttribute('aria-label');
      expect(image).toHaveAttribute('width', '240');
      expect(image).toHaveAttribute('height', String(height));
      const style = getComputedStyle(image);
      expect(style.width).toBe('240px');
      expect(style.height).toBe(`${height}px`);
      expect(style.objectFit).toBe('contain');
    });
    expect(within(root).queryByRole('img')).toBeNull();
    expect(getComputedStyle(images[0]!.parentElement!).marginBottom).toBe(step(2));
  });

  it.each([undefined, 'applications'] as const)('uses applications for page art %j', (art) => {
    const { container } = renderWithTheme(<EmptyState size="page" art={art} description="Nothing yet" />);
    const images = Array.from(container.querySelectorAll('img'));
    expect(images).toHaveLength(2);
    expect(images[0]).toHaveAttribute('src', expect.stringContaining('applications-light.webp'));
    expect(images[1]).toHaveAttribute('src', expect.stringContaining('applications-dark.webp'));
  });

  it.each([undefined, 'section'] as const)('uses the safe section form for size %j', (size) => {
    const { container } = renderWithTheme(
      <EmptyState
        size={size}
        icon={<UnavailableIcon data-testid="icon" />}
        description="No files"
        data-testid="empty"
      />,
    );
    const root = screen.getByTestId('empty');
    const icon = screen.getByTestId('icon');
    expect(icon.parentElement).toHaveAttribute('aria-hidden', 'true');
    expect(icon.parentElement).not.toHaveAttribute('aria-label');
    expect(getComputedStyle(icon).width).toBe(remToPx('2rem'));
    expect(getComputedStyle(icon).height).toBe(remToPx('2rem'));
    expect(getComputedStyle(icon.parentElement!).color.toLowerCase()).toBe('var(--el-palette-role-textmuted)');
    expect(container.querySelector('img')).toBeNull();
    expect(root).not.toHaveAttribute('role');
    expect(root).not.toHaveAttribute('aria-live');
    expect(root).not.toHaveAttribute('aria-label');
    expect(within(root).queryByRole('img')).toBeNull();
  });

  it.each(['page', 'section'] as const)('spaces its own %s content on the scale', (size) => {
    renderWithTheme(
      <EmptyState size={size} title="Nothing yet" description="Create the first item." data-testid="empty" />,
    );
    const root = screen.getByTestId('empty');
    const style = getComputedStyle(root);
    expect(style.display).toBe('flex');
    expect(style.flexDirection).toBe('column');
    expect(style.alignItems).toBe('center');
    expect(style.justifyContent).toBe('center');
    expect(style.textAlign).toBe('center');
    expect(style.gap).toBe(step(2));
    expect([style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft]).toEqual([
      step(6),
      step(size === 'page' ? 3 : 6),
      step(6),
      step(size === 'page' ? 3 : 6),
    ]);
    if (size === 'page') {
      expect(style.width).toBe('100%');
      expect(style.height).toBe('100%');
      expect(style.minHeight).toBe('0px');
    } else {
      expect(style.flexGrow).toBe('1');
    }
    expect(getComputedStyle(screen.getByText('Create the first item.')).maxWidth).toBe(
      remToPx(size === 'page' ? '28rem' : '25rem'),
    );
  });

  it.each(['page', 'section'] as const)('uses the %s typography and text role without a heading', (size) => {
    renderWithTheme(
      <>
        <EmptyState size={size} title="Nothing yet" description="Create the first item." />
        <Typography variant={size === 'page' ? 'headingMedium' : 'headingSmall'} data-testid="title-reference" />
        <Typography variant="bodyMedium" data-testid="description-reference" />
      </>,
    );
    for (const [text, reference] of [
      ['Nothing yet', 'title-reference'],
      ['Create the first item.', 'description-reference'],
    ]) {
      const element = screen.getByText(text!);
      const style = getComputedStyle(element);
      const expected = getComputedStyle(screen.getByTestId(reference!));
      expect(style.color).toBe('var(--el-palette-role-text)');
      for (const property of ['fontSize', 'fontWeight', 'lineHeight', 'letterSpacing'] as const) {
        expect(style[property], property).toBe(expected[property]);
      }
      expect(element).not.toHaveAttribute('aria-label');
    }
    expect(screen.getByText('Nothing yet').tagName).toBe('SPAN');
    expect(screen.getByText('Nothing yet')).not.toHaveAttribute('role');
  });

  it('renders a title alone', () => {
    renderWithTheme(<EmptyState title="Nothing yet" data-testid="empty" />);
    expect(screen.getByTestId('empty').children).toHaveLength(1);
    expect(screen.getByText('Nothing yet')).toBeInTheDocument();
  });

  it('renders a description alone, including ReactNode content', () => {
    renderWithTheme(
      <EmptyState
        description={
          <>
            <strong>No files.</strong> Upload the first file.
          </>
        }
        data-testid="empty"
      />,
    );
    const root = screen.getByTestId('empty');
    expect(root.children).toHaveLength(1);
    expect(root).toHaveTextContent('No files. Upload the first file.');
    expect(within(root).queryByRole('heading')).toBeNull();
  });

  it.each([undefined, null, false, ''])('reserves no icon, description, or actions box for %j', (empty) => {
    renderWithTheme(
      <EmptyState title="Nothing yet" icon={empty} description={empty} actions={empty} data-testid="empty" />,
    );
    expect(screen.getByTestId('empty').children).toHaveLength(1);
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('reserves no title box for an empty title', () => {
    renderWithTheme(<EmptyState title="" description="No files" data-testid="empty" />);
    expect(screen.getByTestId('empty').children).toHaveLength(1);
    expect(screen.getByTestId('empty')).toHaveTextContent('No files');
  });

  it('renders nothing when both the title and the description are empty', () => {
    renderWithTheme(<EmptyState title="" description="" icon={<UnavailableIcon />} data-testid="empty" />);
    expect(screen.queryByTestId('empty')).toBeNull();
  });

  it('keeps a numeric ReactNode instead of treating zero as absent', () => {
    renderWithTheme(<EmptyState description={0} data-testid="empty" />);
    expect(screen.getByTestId('empty').children).toHaveLength(1);
    expect(screen.getByTestId('empty')).toHaveTextContent('0');
  });

  it.each(['page', 'section'] as const)('omits the %s actions box when actions are absent', (size) => {
    renderWithTheme(<EmptyState size={size} title="Nothing yet" data-testid="empty" />);
    const root = screen.getByTestId('empty');
    expect(root.children).toHaveLength(size === 'page' ? 2 : 1);
    expect(root.lastElementChild).toBe(screen.getByText('Nothing yet'));
  });

  it.each(['page', 'section'] as const)('lays out %s actions in reading order after the text', (size) => {
    const create = vi.fn();
    renderWithTheme(
      <EmptyState
        size={size}
        title="Nothing yet"
        description="Create the first item."
        actions={
          <>
            <button type="button" onClick={create}>
              Create
            </button>
            <button type="button">Browse</button>
          </>
        }
        data-testid="empty"
      />,
    );
    const root = screen.getByTestId('empty');
    const buttons = within(root).getAllByRole('button');
    const actions = buttons[0]!.parentElement!;
    const style = getComputedStyle(actions);
    expect(style.display).toBe('flex');
    expect(style.flexDirection).toBe(size === 'page' ? 'column' : 'row');
    expect(style.flexWrap).toBe('wrap');
    expect(style.gap).toBe(step(1.5));
    expect(style.marginTop).toBe(size === 'page' ? step(1) : '0');
    expect(root.lastElementChild).toBe(actions);
    expect(actions.previousElementSibling).toBe(screen.getByText('Create the first item.'));
    expect(buttons.map((button) => button.textContent)).toEqual(['Create', 'Browse']);
    fireEvent.click(buttons[0]!);
    expect(create).toHaveBeenCalledTimes(1);
  });

  it('renders a single action without adding a control', () => {
    renderWithTheme(<EmptyState description="No files" actions={<button type="button">Upload</button>} />);
    expect(screen.getAllByRole('button')).toHaveLength(1);
    expect(screen.getByRole('button', { name: 'Upload' })).toBeInTheDocument();
  });

  it('keeps EntityEmptyState title and description on the same text role', () => {
    renderWithTheme(<EntityEmptyState title="Nothing yet" description="Create the first item." />);
    expect(getComputedStyle(screen.getByText('Nothing yet')).color).toBe('var(--el-palette-role-text)');
    expect(getComputedStyle(screen.getByText('Create the first item.')).color).toBe('var(--el-palette-role-text)');
    expect(screen.getByRole('heading', { name: 'Nothing yet', level: 2 })).toBeInTheDocument();
  });

  it('limits the public API to the supported visual and text combinations', () => {
    // @ts-expect-error A title or a description is required.
    const noText = <EmptyState />;
    // @ts-expect-error A page cannot take an icon.
    const pageIcon = <EmptyState size="page" icon={<svg />} title="Nothing yet" />;
    // @ts-expect-error A section cannot take a picture.
    const sectionArt = <EmptyState size="section" art="skills" title="Nothing yet" />;
    // @ts-expect-error The default section cannot take a picture.
    const implicitSectionArt = <EmptyState art="skills" title="Nothing yet" />;
    // @ts-expect-error The component owns its spacing and colours.
    const styled = <EmptyState title="Nothing yet" sx={{ p: 2 }} />;
    // @ts-expect-error The parent owns placement.
    const classed = <EmptyState title="Nothing yet" className="empty" />;
    // @ts-expect-error Only the three vendored pairs are supported.
    const art: EmptyStateArt = 'custom';
    expect([noText, pageIcon, sectionArt, implicitSectionArt, styled, classed, art]).toHaveLength(7);
  });
});
