import { fireEvent, render, screen } from '@testing-library/react-native';
import { useState } from 'react';

import { fetchProjectSkills } from '@/api/queries/conversationSkills';
import { fetchAgentSkills, fetchToolkitTools } from '@/api/queries/skillsTools';
import { Composer, type PickResult } from '@/features/chat/Composer';
import type { ActiveTrigger } from '@/features/chat/mentions/mentions';
import {
  SKILLS_COMMAND,
  SKILLS_ENTRY_KEY,
  skillInsert,
  skillRows,
  skillsEntryMatches,
  skillSubtitle,
  slashPhase,
  toolInsert,
  toolkitInsert,
  type ToolkitOption,
} from '@/features/chat/slashPicker';
import type { Suggestion, SuggestionState } from '@/features/chat/SuggestionStrip';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const toolkits: ToolkitOption[] = [
  { toolkitId: gid(90), name: 'github' },
  { toolkitId: gid(91), name: 'Jira Cloud' },
];

describe('slashPhase (the two-phase state machine)', () => {
  it('lists toolkits until the second slash, then that toolkit tools', () => {
    expect(slashPhase('', toolkits)).toEqual({ phase: 'toolkit', filter: '' });
    expect(slashPhase('gi', toolkits)).toEqual({ phase: 'toolkit', filter: 'gi' });
    expect(slashPhase('GitHub/', toolkits)).toEqual({ phase: 'tool', toolkit: toolkits[0], filter: '' });
    expect(slashPhase('github/list', toolkits)).toEqual({ phase: 'tool', toolkit: toolkits[0], filter: 'list' });
    expect(slashPhase('gitlab/x', toolkits)).toEqual({ phase: 'unknown_toolkit', name: 'gitlab' });
  });

  it('inserts token-safe text', () => {
    expect(toolkitInsert(toolkits[1])).toBe('/Jira_Cloud/');
    expect(toolInsert(toolkits[0], 'list issues')).toBe('/github/list_issues ');
    expect(skillInsert('summarize')).toBe('~summarize ');
  });
});

describe('the skill phase (ADR-0050 amendment 1, A1.5)', () => {
  const options = [
    { id: gid(1), name: 'summarize', description: 'Short summaries' },
    { id: gid(2), name: 'review', description: '' },
    { id: gid(3), name: 'translate', description: 'Any language' },
  ];

  it('reads "skill <filter>" as the skill phase, before the toolkit lookup', () => {
    expect(slashPhase('skill ', toolkits)).toEqual({ phase: 'skill', filter: '' });
    expect(slashPhase('Skill rev', toolkits)).toEqual({ phase: 'skill', filter: 'rev' });
    // Without the space it is still a toolkit filter, which the Skills entry answers.
    expect(slashPhase('skill', toolkits)).toEqual({ phase: 'toolkit', filter: 'skill' });
  });

  it('offers the Skills entry while what was typed starts "skills"', () => {
    expect(skillsEntryMatches('')).toBe(true);
    expect(skillsEntryMatches('sk')).toBe(true);
    expect(skillsEntryMatches('skill')).toBe(true);
    expect(skillsEntryMatches('git')).toBe(false);
    expect(SKILLS_COMMAND).toBe('/skill ');
  });

  it('lists pinned skills first, then the rest by name, and says which are pinned and untrusted', () => {
    const rows = skillRows(options, [{ skillId: gid(3), untrusted: false }, { skillId: gid(2), untrusted: true }], '');
    expect(rows.map((row) => [row.title, row.badge])).toEqual([
      ['review', 'Pinned, untrusted'],
      ['translate', 'Pinned'],
      ['summarize', null],
    ]);
    expect(rows[0].subtitle).toBe('Skill');
    expect(skillRows(options, [], 'SUM').map((row) => row.title)).toEqual(['summarize']);
  });

  it('puts the argument hint before the description on the second line (issue 3895)', () => {
    expect(skillSubtitle({ description: 'Short summaries', argumentHint: '[file]' })).toBe('[file] · Short summaries');
    expect(skillSubtitle({ description: '', argumentHint: '[file]' })).toBe('[file]');
    expect(skillSubtitle({ description: '' })).toBe('Skill');
    expect(skillRows([{ id: gid(1), name: 'review', description: 'Reviews', argumentHint: '[pr]' }], [], '')[0].subtitle).toBe('[pr] · Reviews');
  });

  it('badges an unpinned foreign skill the project has not trusted, from the listing row alone', () => {
    const rows = skillRows([{ id: gid(8), name: 'imported', description: '', untrusted: true }, { id: gid(9), name: 'own', description: '', untrusted: false }], [], '');
    expect(rows.map((row) => [row.title, row.badge])).toEqual([
      ['imported', 'Untrusted'],
      ['own', null],
    ]);
  });
});

describe('the composer with /skill', () => {
  function Harness({ onSend }: { onSend: jest.Mock }) {
    const [trigger, setTrigger] = useState<ActiveTrigger | null>(null);
    const phase = trigger ? slashPhase(trigger.query, []) : null;
    const suggestions: SuggestionState | null =
      phase?.phase === 'toolkit'
        ? { items: [{ key: SKILLS_ENTRY_KEY, title: 'Skills' }] }
        : phase?.phase === 'skill'
          ? { items: skillRows([{ id: gid(5), name: 'summarize', description: '' }], [{ skillId: gid(5), untrusted: false }], phase.filter).map((row) => ({ key: row.key, title: row.title })) }
          : null;
    const pick = (picked: ActiveTrigger, item: Suggestion): PickResult => {
      const current = slashPhase(picked.query, []);
      if (current.phase === 'skill') return { insert: skillInsert(item.title) };
      return item.key === SKILLS_ENTRY_KEY ? { insert: SKILLS_COMMAND } : { error: 'no' };
    };
    return (
      <Composer
        busy={false}
        onSend={onSend}
        externalTriggers={['/']}
        onTriggerChange={setTrigger}
        externalSuggestions={suggestions}
        onPickExternal={pick}
      />
    );
  }

  it('opens through the Skills entry and inserts the ~name token, never the text /skill', async () => {
    const onSend = jest.fn(() => null);
    await render(<Harness onSend={onSend} />);
    await fireEvent.changeText(screen.getByLabelText('Message'), '/sk');
    await fireEvent.press(await screen.findByLabelText('Skills'));
    expect(screen.getByLabelText('Message').props.value).toBe('/skill ');
    await fireEvent.press(await screen.findByLabelText('summarize'));
    expect(screen.getByLabelText('Message').props.value).toBe('~summarize ');
    await fireEvent.press(screen.getByLabelText('Send'));
    expect(onSend).toHaveBeenCalledWith({ text: '~summarize ', mentions: null });
  });

  it('opens straight from a typed /skill <filter>', async () => {
    await render(<Harness onSend={jest.fn(() => null)} />);
    await fireEvent.changeText(screen.getByLabelText('Message'), '/skill sum');
    await fireEvent.press(await screen.findByLabelText('summarize'));
    expect(screen.getByLabelText('Message').props.value).toBe('~summarize ');
  });
});

describe('the composer with "/" (phase 1 → phase 2)', () => {
  function Harness({ onSend }: { onSend: jest.Mock }) {
    const [trigger, setTrigger] = useState<ActiveTrigger | null>(null);
    const phase = trigger ? slashPhase(trigger.query, toolkits) : null;
    const suggestions: SuggestionState | null =
      phase?.phase === 'toolkit'
        ? { items: toolkits.map((t) => ({ key: `toolkit-${t.toolkitId}`, title: t.name })) }
        : phase?.phase === 'tool'
          ? { items: [{ key: 'tool-list_issues', title: 'list_issues' }, { key: 'tool-create_issue', title: 'create_issue' }] }
          : null;
    const pick = (picked: ActiveTrigger, item: Suggestion): PickResult => {
      const current = slashPhase(picked.query, toolkits);
      if (current.phase === 'toolkit') return { insert: toolkitInsert(toolkits.find((t) => `toolkit-${t.toolkitId}` === item.key)!) };
      if (current.phase === 'tool') return { insert: toolInsert(current.toolkit, item.title) };
      return { error: 'no' };
    };
    return (
      <Composer
        busy={false}
        onSend={onSend}
        externalTriggers={['/']}
        onTriggerChange={setTrigger}
        externalSuggestions={suggestions}
        onPickExternal={pick}
      />
    );
  }

  it('picks a toolkit, then a tool, and sends the words', async () => {
    const onSend = jest.fn(() => null);
    await render(<Harness onSend={onSend} />);
    await fireEvent.changeText(screen.getByLabelText('Message'), 'run /gi');
    await fireEvent.press(await screen.findByLabelText('github'));
    expect(screen.getByLabelText('Message').props.value).toBe('run /github/');
    await fireEvent.press(await screen.findByLabelText('list_issues'));
    expect(screen.getByLabelText('Message').props.value).toBe('run /github/list_issues ');
    await fireEvent.press(screen.getByLabelText('Send'));
    expect(onSend).toHaveBeenCalledWith({ text: 'run /github/list_issues ', mentions: null });
  });
});

describe('skills and toolkit tools (1.1 reads)', () => {
  beforeEach(() => {
    __resetSessionForTests();
    setSession({ serverOrigin: FAKE_ORIGIN, projectId: gid(7) });
    setCredential({ kind: 'pat', token: 't' });
  });

  it('reads the union of `skills` and `items`, once per name', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/application_skills/prompt_lib/${gid(7)}/${gid(310)}`, {
      status: 200,
      body: {
        items: [{ id: gid(4), name: 'summarize', description: 'Short summaries', project_id: gid(7), is_default: false, type: 'skill', created_at: '2026-10-05T09:00:00Z', updated_at: '0001-01-01T00:00:00Z' }],
        total: 1,
        page: 1,
        page_size: 50,
        total_pages: 1,
        max_skills: 5,
        skills: [{ skill_id: gid(4), name: 'summarize', description: 'Short summaries', version_name: 'base', version_missing: false }],
      },
    });
    await expect(fetchAgentSkills(gid(7), gid(310), server.client)).resolves.toEqual([{ name: 'summarize', description: 'Short summaries' }]);
  });

  // Issue 3895 (client contract 1.134): a skill whose frontmatter says `user-invocable: false` is not offered,
  // and a skill's argument hint rides along. A server before 1.134 sends neither field.
  it('leaves out an agent skill that says user_invocable false and carries the hint', async () => {
    const server = fakeServer();
    const row = { project_id: gid(7), is_default: false, type: 'skill', created_at: '2026-10-05T09:00:00Z', updated_at: '0001-01-01T00:00:00Z' };
    server.on('GET', `/elitea_core/application_skills/prompt_lib/${gid(7)}/${gid(310)}`, {
      status: 200,
      body: {
        items: [
          { ...row, id: '4', name: 'summarize', description: 'Short summaries', user_invocable: true, argument_hint: '[file]' },
          { ...row, id: '5', name: 'internal', description: 'Model only', user_invocable: false },
        ],
        total: 2,
        page: 1,
        page_size: 50,
        total_pages: 1,
        max_skills: 5,
        skills: [
          { skill_id: gid(4), name: 'summarize', description: 'Short summaries', version_name: 'base', version_missing: false },
          { skill_id: gid(5), name: 'internal', description: 'Model only', version_name: 'base', version_missing: false },
        ],
      },
    });
    await expect(fetchAgentSkills(gid(7), gid(310), server.client)).resolves.toEqual([{ name: 'summarize', description: 'Short summaries', argumentHint: '[file]' }]);
  });

  it('leaves out a project skill that says user_invocable false, carries the hint, and offers every skill of a server before 1.134', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/skills/prompt_lib/${gid(7)}`, {
      status: 200,
      body: {
        items: [
          { id: gid(4), name: 'summarize', description: 'Short', argument_hint: ' [file] ' },
          { id: gid(5), name: 'internal', description: '', user_invocable: false },
          { id: gid(6), name: 'translate', description: '' },
        ],
        total: 3,
        page: 1,
        page_size: 100,
        total_pages: 1,
      },
    });
    const options = await fetchProjectSkills(gid(7), server.client);
    expect(options).toEqual([
      { id: gid(5), name: 'internal', description: '', untrusted: false, userInvocable: false },
      { id: gid(4), name: 'summarize', description: 'Short', untrusted: false, argumentHint: '[file]' },
      { id: gid(6), name: 'translate', description: '', untrusted: false },
    ]);
    // The /skill picker leaves the hidden one out, unless it is pinned (so it can be unpinned).
    expect(skillRows(options, [], '').map((row) => row.title)).toEqual(['summarize', 'translate']);
    expect(skillRows(options, [{ skillId: gid(5), untrusted: false }], '').map((row) => [row.title, row.badge])).toEqual([
      ['internal', 'Pinned'],
      ['summarize', null],
      ['translate', null],
    ]);
  });

  it("lists a toolkit's tools, and reads discovery switched off as not available", async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/toolkit_available_tools/prompt_lib/${gid(7)}/${gid(90)}`, {
      status: 200,
      body: { tools: [{ name: 'list_issues', description: 'List issues' }, { name: '', description: 'x' }], args_schemas: {} },
    });
    await expect(fetchToolkitTools(gid(7), gid(90), server.client)).resolves.toEqual([{ name: 'list_issues', description: 'List issues' }]);
    server.on('GET', `/elitea_core/toolkit_available_tools/prompt_lib/${gid(7)}/${gid(90)}`, { status: 503, body: { error: 'discovery is not enabled' } });
    await expect(fetchToolkitTools(gid(7), gid(90), server.client)).resolves.toBeNull();
  });
});
