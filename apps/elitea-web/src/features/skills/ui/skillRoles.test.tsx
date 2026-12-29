/**
 * The comparison of two versions of a skill takes its spacing from the scale,
 * and the frame of the instructions preview takes its colour from a theme role
 * (ADR-0062 stage 4).
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { renderWithProviders } from '../__tests__/testUtils';
import type { SkillVersion } from '../model/types';
import { SkillCompareModal } from './SkillCompareModal';
import { SkillForm } from './SkillForm';

const BASE: SkillVersion = { id: '00000011-0000-4000-8001-000000000000', name: 'base', instructions: 'Be brief.', tags: [] };
const NEXT: SkillVersion = { id: '00000012-0000-4000-8001-000000000000', name: 'v2', instructions: 'Be thorough.', tags: [] };

const gapOf = (element: Element | null | undefined): string => getComputedStyle(element as Element).gap;

describe('the comparison of two versions of a skill', () => {
  it('has the scale between its parts, between the versions, between the fields and under the name of a field', () => {
    renderWithProviders(<SkillCompareModal open onClose={vi.fn()} versions={[BASE, NEXT]} leftVersionKey={BASE.id ?? ''} />);
    const field = screen.getByText('Instructions').parentElement;
    const fields = field?.parentElement;
    const content = fields?.parentElement;
    expect(gapOf(field)).toBe(spacingStep(1));
    expect(gapOf(fields)).toBe(spacingStep(3));
    expect(gapOf(content?.firstElementChild)).toBe(spacingStep(2));
    expect(gapOf(content)).toBe(spacingStep(3));
  });
});

describe('the preview of the instructions', () => {
  it('has the border role in its frame', async () => {
    renderWithProviders(<SkillForm value={{ name: 'Reviewer', description: 'Reviews.', instructions: 'Be brief.', tags: [] }} onChange={vi.fn()} />);
    await userEvent.click(screen.getByRole('button', { name: 'Preview' }));
    expect(rulesOf(screen.getByTestId('skill-instructions-preview'))).toContain('border: 0.0625rem solid var(--el-palette-role-border);');
  });
});
