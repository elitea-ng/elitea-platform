import { describe, expect, it } from 'vitest';

import { readMermaidThemeSettings } from './mermaidTheme';

describe('readMermaidThemeSettings', () => {
  it('draws node borders and edges in the strong border role, not the hairline', () => {
    const element = document.createElement('div');
    element.style.setProperty('--el-palette-role-borderStrong', 'strong-border-value');
    element.style.setProperty('--el-palette-border-lines', 'hairline-value');
    document.body.append(element);
    const { themeVariables } = readMermaidThemeSettings(element);
    element.remove();
    for (const name of ['nodeBorder', 'primaryBorderColor', 'secondaryBorderColor', 'tertiaryBorderColor', 'clusterBorder', 'lineColor']) {
      expect(themeVariables[name], name).toBe('strong-border-value');
    }
  });
});
