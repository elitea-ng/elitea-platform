import { describe, expect, it } from 'vitest';

import type { AvailableConfigurationType, ConfigurationItem, ConfigurationsListResponse } from '@/shared/api/configurationsApi';

import { buildInstructionRows, missingPlaceholders, placeholdersOf } from './platformTextsModel';

const types: AvailableConfigurationType[] = [
  {
    type: 'service_prompt',
    config_schema: {
      properties: {
        data: {
          properties: {
            key: { enum: ['edit_application_draft', 'code_assistant', 'skill_generator'] },
            prompt: { default_by_key: { edit_application_draft: 'Edit {current_config} with {{literal}}', code_assistant: 'Write code', skill_generator: 'x' } },
          },
        },
      },
    },
  },
];

function row(key: string, prompt: string, shared = false): ConfigurationItem {
  return { id: `${key}-id`, project_id: 'p', elitea_title: key, label: key, type: 'service_prompt', section: 'service_prompts', shared, data: { key, prompt } };
}

describe('placeholders', () => {
  it('finds single-brace names and ignores escaped braces', () => {
    expect(placeholdersOf('a {x} {{y}} {x} {z_1}')).toEqual(['x', 'z_1']);
  });
  it('names the ones a new text lost', () => {
    expect(missingPlaceholders('{a} {b}', 'only {a}')).toEqual(['b']);
    expect(missingPlaceholders('{a}', '{a} more')).toEqual([]);
  });
});

describe('buildInstructionRows', () => {
  it('lists every allowed key with the built-in text when nothing is saved', () => {
    const rows = buildInstructionRows(undefined, types);
    expect(rows.map((r) => r.key)).toEqual(['code_assistant', 'edit_application_draft']); // skill_generator: nothing reads it, so no row
    expect(rows.every((r) => !r.changed && r.rowId === undefined)).toBe(true);
    expect(rows[0]?.text).toBe('Write code');
  });
  it('marks a saved text that differs, reads the shared bucket, and treats an equal text as unchanged', () => {
    const data = {
      items: [],
      shared: { items: [row('code_assistant', 'Mine'), row('edit_application_draft', 'Edit {current_config} with {{literal}}')] },
    } as unknown as ConfigurationsListResponse;
    const rows = buildInstructionRows(data, types);
    expect(rows[0]).toMatchObject({ key: 'code_assistant', changed: true, text: 'Mine', rowId: 'code_assistant-id' });
    expect(rows[1]).toMatchObject({ key: 'edit_application_draft', changed: false, rowId: 'edit_application_draft-id' });
  });
  it('falls back to the built-in text for a blank saved text', () => {
    const data = { items: [row('code_assistant', '  ')] } as unknown as ConfigurationsListResponse;
    expect(buildInstructionRows(data, types)[0]).toMatchObject({ text: 'Write code', changed: false });
  });
});

describe('names', () => {
  it('uses the names people know, not the keys', () => {
    const rows = buildInstructionRows(undefined, types);
    expect(rows.map((r) => r.label)).toEqual(['AI helper: Code node', 'Edit with AI']);
    expect(rows[1]?.usedIn).toBe('Agents and skills: Edit with AI');
  });
  it('shows no row for a key nothing reads, even when a text is saved for it', () => {
    const data = { items: [row('skill_generator', 'Mine')] } as unknown as ConfigurationsListResponse;
    expect(buildInstructionRows(data, types).map((r) => r.key)).not.toContain('skill_generator');
  });
});
