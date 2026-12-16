import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { YamlCodeEditor } from './YamlCodeEditor';

describe('YamlCodeEditor copy notice (#3785)', () => {
  it('confirms the copy with a toast once the clipboard took the text', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    renderWithTheme(<YamlCodeEditor code={'id: a\n'} onChangeCode={vi.fn()} />);

    fireEvent.click(screen.getByTestId('pipeline-yaml-copy-button'));

    expect(writeText).toHaveBeenCalled();
    expect(await screen.findByTestId('pipeline-yaml-copied-toast')).toHaveTextContent('copied to the clipboard');
  });
});
