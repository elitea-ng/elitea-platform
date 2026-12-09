import Typography from '@mui/material/Typography';
import { act, fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { Avatar, type AvatarSize } from '.';

const sizes = [
  [20, 'labelSmall'],
  [24, 'labelSmall'],
  [28, 'labelMedium'],
  [32, 'labelMedium'],
  [36, 'headingMedium'],
  [44, 'headingMedium'],
  [64, 'headingLarge'],
] as const;

describe('Avatar', () => {
  it.each([
    ['Ada', 'A'],
    ['ada lovelace', 'AL'],
    ['  Ada  \t Lovelace \n ', 'AL'],
    ['Augusta Ada Lovelace', 'AL'],
    ['😀 Ada', '😀A'],
    ['𠮷野 太郎', '𠮷太'],
  ])('takes the first and last initials from %j', (name, initials) => {
    renderWithTheme(<Avatar name={name} size={24} alt="Person" />);
    expect(screen.getByRole('img', { name: 'Person' })).toHaveTextContent(initials);
    expect(screen.getByText(initials)).toHaveAttribute('aria-hidden', 'true');
  });

  it.each(['', '   '])('uses initials when src is %j', (src) => {
    const { container } = renderWithTheme(<Avatar name="Ada Lovelace" src={src} size={24} />);
    expect(screen.getByText('AL')).toBeInTheDocument();
    expect(container.querySelector('img')).toBeNull();
  });

  it('shows a photo with cover sizing and exactly one accessible name', () => {
    renderWithTheme(<Avatar name="Ada Lovelace" src="/portrait.png" size={32} alt="Ada Lovelace" />);
    const image = screen.getByRole('img', { name: 'Ada Lovelace' });
    expect(image.tagName).toBe('IMG');
    expect(image).toHaveAttribute('src', '/portrait.png');
    expect(getComputedStyle(image).objectFit).toBe('cover');
    expect(screen.getAllByRole('img', { name: 'Ada Lovelace' })).toHaveLength(1);
    expect(image.parentElement).not.toHaveAttribute('role');
    expect(image.parentElement).not.toHaveAttribute('aria-label');
    expect(image.parentElement).not.toHaveAttribute('aria-hidden');
  });

  it('lets MUI replace a failed photo with initials and transfer the name to the root', () => {
    // Observe real Image instances. MUI loads through a detached image in jsdom.
    const images = vi.spyOn(window, 'Image');
    try {
      const { rerender } = renderWithTheme(
        <Avatar name="Ada Lovelace" src="/broken.png" size={32} alt="Ada Lovelace" />,
      );
      const image = screen.getByRole('img', { name: 'Ada Lovelace' });
      const loader = images.mock.results[0]?.value as HTMLImageElement;
      expect(loader).toBeInstanceOf(HTMLImageElement);
      act(() => {
        fireEvent.error(loader);
      });
      expect(image).not.toBeInTheDocument();
      const fallback = screen.getByRole('img', { name: 'Ada Lovelace' });
      expect(fallback.tagName).toBe('DIV');
      expect(fallback).toHaveTextContent('AL');
      expect(screen.getAllByRole('img', { name: 'Ada Lovelace' })).toHaveLength(1);
      expect(screen.getByText('AL')).toHaveAttribute('aria-hidden', 'true');

      rerender(<Avatar name="Ada Lovelace" src="/next.png" size={32} alt="Ada Lovelace" />);
      expect(screen.getByRole('img', { name: 'Ada Lovelace' })).toHaveAttribute('src', '/next.png');
      expect(screen.queryByText('AL')).toBeNull();
    } finally {
      images.mockRestore();
    }
  });

  it.each(['', '  \t\n '])('uses the person icon for a blank name %j', (name) => {
    const { container } = renderWithTheme(<Avatar name={name} size={24} alt="Person" />);
    expect(screen.getByTestId('PersonOutlinedIcon')).toHaveAttribute('aria-hidden', 'true');
    expect(screen.getByRole('img', { name: 'Person' })).toHaveTextContent('');
    expect(container.querySelector('img')).toBeNull();
    expect(screen.queryByText('?')).toBeNull();
  });

  it('shows the deleted-person icon before a photo or initials', () => {
    const { container } = renderWithTheme(
      <Avatar name="Ada Lovelace" src="/portrait.png" size={24} deleted alt="Deleted person" />,
    );
    expect(screen.getByTestId('PersonOffOutlinedIcon')).toHaveAttribute('aria-hidden', 'true');
    expect(screen.getByRole('img', { name: 'Deleted person' })).toBeInTheDocument();
    expect(screen.getAllByRole('img')).toHaveLength(1);
    expect(container.querySelector('img')).toBeNull();
    expect(screen.queryByText('AL')).toBeNull();
    expect(screen.queryByTestId('PersonOutlinedIcon')).toBeNull();
  });

  it.each(sizes)('renders edge %i with the whole %s typography variant', (size, variant) => {
    renderWithTheme(
      <>
        <Avatar name="Ada Lovelace" size={size} alt="Person" />
        <Typography variant={variant} data-testid="reference">
          Reference
        </Typography>
      </>,
    );
    const style = getComputedStyle(screen.getByRole('img', { name: 'Person' }));
    expect(style.width).toBe(`${size}px`);
    expect(style.height).toBe(`${size}px`);
    const reference = getComputedStyle(screen.getByTestId('reference'));
    for (const property of ['fontSize', 'fontWeight', 'lineHeight', 'letterSpacing'] as const) {
      expect(style[property], property).toBe(reference[property]);
    }
  });

  it.each(sizes)('renders icons at half of edge %i', (size) => {
    const { rerender } = renderWithTheme(<Avatar name="" size={size} />);
    expect(getComputedStyle(screen.getByTestId('PersonOutlinedIcon')).width).toBe(`${Math.round(size / 2)}px`);
    expect(getComputedStyle(screen.getByTestId('PersonOutlinedIcon')).height).toBe(`${Math.round(size / 2)}px`);
    rerender(<Avatar name="Ada Lovelace" size={size} deleted />);
    expect(getComputedStyle(screen.getByTestId('PersonOffOutlinedIcon')).width).toBe(`${Math.round(size / 2)}px`);
    expect(getComputedStyle(screen.getByTestId('PersonOffOutlinedIcon')).height).toBe(`${Math.round(size / 2)}px`);
  });

  it('uses the legacy 20px edge when a required size is undefined at runtime', () => {
    const size = undefined as unknown as AvatarSize;
    renderWithTheme(<Avatar name="" size={size} alt="Person" />);
    const style = getComputedStyle(screen.getByRole('img', { name: 'Person' }));
    expect(style.width).toBe('20px');
    expect(style.height).toBe('20px');
    expect(getComputedStyle(screen.getByTestId('PersonOutlinedIcon')).width).toBe('10px');
    expect(getComputedStyle(screen.getByTestId('PersonOutlinedIcon')).height).toBe('10px');
  });

  it.each([
    [undefined, 'radiusPill'],
    ['circle', 'radiusPill'],
    ['rounded', 'radiusSm'],
  ] as const)('renders shape %j with %s', (shape, radius) => {
    renderWithTheme(<Avatar name="Ada" size={24} shape={shape} alt="Person" />);
    expect(getComputedStyle(screen.getByRole('img', { name: 'Person' })).borderRadius).toBe(
      `var(--el-shape-${radius})`,
    );
  });

  it.each([
    { name: 'Ada Lovelace' },
    { name: '' },
    { name: 'Ada Lovelace', deleted: true },
    { name: 'Ada Lovelace', src: '/portrait.png' },
  ])('uses the selected fill and text roles for %j', (props) => {
    renderWithTheme(<Avatar {...props} size={24} alt="Person" />);
    const image = screen.getByRole('img', { name: 'Person' });
    const root = image.tagName === 'IMG' ? image.parentElement : image;
    expect(root).not.toBeNull();
    const style = getComputedStyle(root as Element);
    expect(style.backgroundColor).toBe('var(--el-palette-role-selected)');
    expect(style.color).toBe('var(--el-palette-role-text)');
  });

  it.each([undefined, '', '   '])('keeps initials, icons, and photos decorative for alt %j', (alt) => {
    const { container, rerender } = renderWithTheme(<Avatar name="Ada Lovelace" size={24} alt={alt} />);
    const check = () => {
      expect(container.firstElementChild).toHaveAttribute('aria-hidden', 'true');
      expect(container.querySelector('[aria-label]')).toBeNull();
      expect(container.querySelector('[role="img"]')).toBeNull();
      expect(screen.queryByRole('img')).toBeNull();
    };
    check();
    rerender(<Avatar name="" size={24} alt={alt} />);
    check();
    rerender(<Avatar name="Ada" size={24} deleted alt={alt} />);
    check();
    rerender(<Avatar name="Ada" size={24} src="/portrait.png" alt={alt} />);
    check();
    expect(container.querySelector('img')).toHaveAttribute('alt', '');
  });

  it('keeps the public API limited to person-avatar props and the supported sizes', () => {
    // @ts-expect-error The size is required.
    const noSize = <Avatar name="Ada" />;
    // @ts-expect-error MUI's default edge is not a supported size.
    const muiSize: AvatarSize = 40;
    // @ts-expect-error A parent controls layout. The avatar owns its styles.
    const styled = <Avatar name="Ada" size={24} sx={{ opacity: 0.5 }} />;
    // @ts-expect-error A button around the avatar handles clicks.
    const clickable = <Avatar name="Ada" size={24} onClick={() => {}} />;
    expect([noSize, muiSize, styled, clickable]).toHaveLength(4);
  });
});
