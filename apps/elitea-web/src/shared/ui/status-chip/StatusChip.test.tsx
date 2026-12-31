import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { StatusChip, StatusDot } from '.';

describe('StatusChip', () => {
  it('label: a dot and the word, no MUI chip', () => {
    const { container } = renderWithTheme(
      <StatusChip
        tone="success"
        label="Active"
        data-testid="s"
      />,
    );
    expect(screen.getByText('Active')).toBeInTheDocument();
    expect(screen.getByTestId('s')).toHaveAttribute('data-tone', 'success');
    expect(screen.getByTestId('s')).toHaveAttribute('data-variant', 'label');
    expect(container.querySelector('[aria-hidden="true"][data-tone="success"]')).not.toBeNull();
  });

  it('label: an icon replaces the dot', () => {
    const { container } = renderWithTheme(
      <StatusChip
        tone="warning"
        label="Warning"
        icon={<svg data-testid="icon" />}
      />,
    );
    expect(screen.getByTestId('icon')).toBeInTheDocument();
    expect(container.querySelector('[aria-hidden="true"][data-tone]')).toBeNull();
  });

  it('chip: the word on a soft fill of its tone, with no dot and no outline', () => {
    renderWithTheme(
      <StatusChip
        tone="danger"
        label="Failed"
        variant="chip"
        data-testid="s"
      />,
    );
    const chip = screen.getByTestId('s');
    expect(chip).toHaveTextContent('Failed');
    expect(chip).toHaveAttribute('data-tone', 'danger');
    expect(chip).toHaveAttribute('data-variant', 'chip');
    expect(chip.querySelector('[aria-hidden="true"]')).toBeNull();
    const rules = Array.from(document.styleSheets)
      .flatMap((sheet) => Array.from(sheet.cssRules))
      .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && Array.from(chip.classList).some((name) => rule.selectorText === `.${name}`))
      .map((rule) => rule.cssText)
      .join(' ');
    expect(rules).toContain('--el-palette-role-danger');
    expect(rules).not.toContain('border:');
    // The word that a chosen row takes (`lib/rowFill`).
    expect(rules).toMatch(/--status-ink-chosen: *color-mix\(in srgb, *var\(--el-palette-role-danger\) 60%/);
    expect(rules).toContain('--el-shape-radiusSm');
  });

  it('chip: keeps the icon the caller gives', () => {
    renderWithTheme(
      <StatusChip
        tone="danger"
        label="Failed"
        variant="chip"
        icon={<svg data-testid="icon" />}
      />,
    );
    expect(screen.getByTestId('icon')).toBeInTheDocument();
  });

  it('chip: an icon that a condition leaves out adds no dot', () => {
    renderWithTheme(<StatusChip tone="danger" label="Failed" variant="chip" icon={null} data-testid="s" />);
    expect(screen.getByTestId('s').querySelector('[aria-hidden="true"]')).toBeNull();
    // Without a tooltip a status is no tab stop.
    expect(screen.getByTestId('s')).not.toHaveAttribute('tabindex');
  });

  it('tooltip: describes the status and does not replace its word', async () => {
    renderWithTheme(
      <StatusChip
        tone="warning"
        label="Pending"
        variant="chip"
        tooltip="Waits for an owner"
        data-testid="s"
      />,
    );
    const chip = screen.getByTestId('s');
    expect(chip).not.toHaveAttribute('aria-label');
    expect(chip).toHaveAttribute('tabindex', '0');
    fireEvent.mouseOver(chip);
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Waits for an owner');
    expect(chip).toHaveTextContent('Pending');
  });

  it('an empty tooltip adds no tab stop', () => {
    renderWithTheme(
      <StatusChip
        tone="warning"
        label="Pending"
        variant="chip"
        tooltip=""
        data-testid="s"
      />,
    );
    expect(screen.getByTestId('s')).not.toHaveAttribute('tabindex');
  });

  it('text: no outline', () => {
    renderWithTheme(
      <StatusChip
        tone="info"
        label="Queued"
        variant="text"
        data-testid="s"
      />,
    );
    expect(screen.getByTestId('s')).toHaveAttribute('data-variant', 'text');
    expect(screen.getByText('Queued')).toBeInTheDocument();
  });

  it('icon: the word is kept for screen readers only', () => {
    renderWithTheme(
      <StatusChip
        tone="neutral"
        label="Expired"
        variant="icon"
        data-testid="s"
      />,
    );
    const word = screen.getByText('Expired');
    expect(getComputedStyle(word).position).toBe('absolute');
    expect(getComputedStyle(word).overflow).toBe('hidden');
    // The box holds the hidden word, so it adds no scroll extent further out.
    expect(getComputedStyle(screen.getByTestId('s')).position).toBe('relative');
  });

  it('label: the word in role.text, muted in role.textMuted; other variants refuse muted', () => {
    renderWithTheme(
      <>
        <StatusChip
          tone="neutral"
          label="Expired"
          muted
        />
        <StatusChip
          tone="neutral"
          label="Never"
        />
      </>,
    );
    expect(getComputedStyle(screen.getByText('Expired')).color).toBe('var(--el-palette-role-textMuted)');
    expect(getComputedStyle(screen.getByText('Never')).color).toBe('var(--el-palette-role-text)');
    // @ts-expect-error `muted` is for the label variant only.
    const refused = <StatusChip tone="neutral" label="Expired" variant="chip" muted />;
    expect(refused).toBeTruthy();
  });
});

describe('StatusDot', () => {
  it('is decoration with its tone', () => {
    renderWithTheme(
      <StatusDot
        tone="warning"
        data-testid="d"
      />,
    );
    const dot = screen.getByTestId('d');
    expect(dot).toHaveAttribute('aria-hidden', 'true');
    expect(dot).toHaveAttribute('data-tone', 'warning');
  });
});
