import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { formatHex, hslaToRgba } from '../color';
import { washOver } from '../contrast';
import { contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK, ROLE_GROUP } from '../tokens';
import { resolveScheme } from '../toMuiPalette';

/**
 * issue 4753: the labels that were drawn in `role.primary`, the fill of a button,
 * take `role.primaryText`. On the dark theme the fill reads 2.2 to 2.7 to 1 on
 * the surfaces a label sits on; the text colour reads 4.5 to 1 or more on
 * each, bare and under the washes those labels sit on (a hover, the selected
 * pill). Icons, which need 3 to 1, follow the same colour. A brand pack that
 * pins `role.primaryText` itself is responsible for its contrast: the floor
 * holds the colour the pack leaves to the app, not one it sets on purpose.
 */

const SCHEMES = ['light', 'dark'] as const;
const roleId = (role: string) => `${ROLE_GROUP}.${role}`;

/** The labels of issue 4753, with the surface wash each sits on. */
const LABELS = [
  { file: 'src/features/agents/ui/generate-agent-modal/GenerateAgentButton.tsx', wash: 'hover' },
  { file: 'src/features/settings/ui/project-context/GenerateProjectContextButton.tsx', wash: 'hover' },
  { file: 'src/features/chat-messages/ui/ActionView.tsx', wash: 'hover' },
  { file: 'src/features/chat-messages/ui/sub-agent-section/SubAgentAccordion.tsx', wash: 'hover' },
  { file: 'src/features/chat-messages/ui/chat-box/CloseAgentMessageRow.tsx', wash: 'hover' },
  { file: 'src/shared/ui/sub-agent-lane/SubAgentLaneCard.tsx', wash: 'hover' },
  { file: 'src/widgets/chat-box/ui/ChatBoxStatusPill.tsx', wash: 'selected' },
] as const;

describe('role.primaryText under the labels of issue 4753', () => {
  it.each(SCHEMES)('reads 4.5 to 1 on each base surface, bare and under its wash, in %s', (scheme) => {
    const record = DEFAULT_BRAND_PACK.schemes[scheme];
    const text = record[roleId('primaryText')] as string;
    for (const { file, wash } of LABELS) {
      expect(record[roleId(wash)], `${wash} is a role of the pack`).toBeDefined();
      for (const base of ['bg', 'surface', 'elevated']) {
        const ground = record[roleId(base)] as string;
        const under = washOver(record[roleId(wash)] as string, ground);
        for (const surface of [ground, under]) {
          const ratio = contrastRatio(text, surface) as number;
          expect(ratio, `${file} on ${base} (${wash}) in ${scheme}`).toBeGreaterThanOrEqual(4.5);
        }
      }
    }
  });

  it.each(SCHEMES)('keeps 4.5 to 1 under the selected wash for a pack that gives only a hue, in %s', (scheme) => {
    for (const hue of [0, 40, 80, 120, 160, 200, 240, 280, 320]) {
      const brand = { hue: formatHex(hslaToRgba({ h: hue, s: 0.7, l: 0.5, a: 1 })) };
      const resolved = resolveScheme({}, brand, scheme);
      const text = resolved[roleId('primaryText')] as string;
      for (const base of ['bg', 'surface', 'elevated']) {
        const ground = resolved[roleId(base)] as string;
        const under = washOver(resolved[roleId('selected')] as string, ground);
        const ratio = contrastRatio(text, under) as number;
        expect(ratio, `hue ${hue} on ${base} in ${scheme}`).toBeGreaterThanOrEqual(4.5);
      }
    }
  });

  it('is what the fill is not, in the dark scheme: the fill misses 3 to 1 on a raised surface', () => {
    const record = DEFAULT_BRAND_PACK.schemes.dark;
    const fill = record[roleId('primary')] as string;
    const elevated = record[roleId('elevated')] as string;
    expect(contrastRatio(fill, elevated) as number).toBeLessThan(3);
    expect(contrastRatio(record[roleId('primaryText')] as string, elevated) as number).toBeGreaterThanOrEqual(4.5);
  });

  it('is what each of those files uses for its colour', () => {
    const appDir = join(import.meta.dirname, '..', '..', '..', '..');
    for (const { file } of LABELS) {
      const source = readFileSync(join(appDir, file), 'utf8');
      expect(source, file).toContain('role.primaryText');
      expect(source, file).not.toMatch(/(?<![\w-])color\s*:\s*(?:\$\{)?['"`]?(?:theme\.(?:vars\.)?palette\.role\.primary|role\.primary|theme\.(?:vars\.)?palette\.primary\.main|primary\.main)(?!\w)/);
    }
  });
});
