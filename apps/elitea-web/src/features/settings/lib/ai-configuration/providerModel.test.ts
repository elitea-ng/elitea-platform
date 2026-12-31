import { describe, expect, it } from 'vitest';

import {
  buildPageModel,
  groupByProvider,
  modelRemovalImpact,
  originOf,
  providerRefOf,
  providerRemovalImpact,
  shadowedByKey,
  shadowedByOf,
  statusOf,
  type BuildInput,
} from './providerModel';

const PROJECT = '00000001-0000-4000-8001-000000000000';
const OTHER = '00000002-0000-4000-8001-000000000000';
const PUBLIC = '00000099-0000-4000-8001-000000000000';

const provider = (id: string, title: string, over: Record<string, unknown> = {}): Record<string, unknown> => ({
  id,
  project_id: PROJECT,
  elitea_title: title,
  label: title,
  type: 'open_ai',
  section: 'ai_credentials',
  shared: false,
  status_ok: true,
  data: { api_base: 'https://api.example.test/v1' },
  ...over,
});

const model = (id: string, name: string, ref: string | null, over: Record<string, unknown> = {}): Record<string, unknown> => ({
  id,
  project_id: PROJECT,
  elitea_title: id,
  label: name,
  type: 'llm_model',
  section: 'llm',
  shared: false,
  status_ok: true,
  data: { name, ai_credentials: ref === null ? null : { elitea_title: ref, private: false } },
  ...over,
});

function input(over: Partial<BuildInput> & Pick<BuildInput, 'configurationsBySection'>): BuildInput {
  return {
    projectId: PROJECT,
    publicProjectId: PUBLIC,
    canEdit: true,
    health: {},
    defaultValues: {},
    capabilitiesByModel: new Map(),
    ...over,
  };
}

describe('where a row comes from', () => {
  it('tells this project, the public project and another project apart', () => {
    expect(originOf(PROJECT, PROJECT, PUBLIC)).toBe('own');
    expect(originOf(PUBLIC, PROJECT, PUBLIC)).toBe('platform');
    expect(originOf(OTHER, PROJECT, PUBLIC)).toBe('shared');
    expect(originOf(7, '7', '1')).toBe('own');
  });

  it('is own, not platform, when the project is the public one', () => {
    expect(originOf(PUBLIC, PUBLIC, PUBLIC)).toBe('own');
  });
});

describe('what a status says', () => {
  it('lets a failed live check win over a stored good status, and keeps the provider words', () => {
    expect(statusOf({ status_ok: true }, { status: 'failed', message: 'bad key' })).toEqual({ status: 'failed', message: 'bad key' });
  });

  it('calls a row the server stored as unusable unusable, even when a check says ok', () => {
    expect(statusOf({ status_ok: false }, { status: 'ok' })).toEqual({ status: 'unusable' });
    expect(statusOf({ status_ok: false }, undefined)).toEqual({ status: 'unusable' });
  });

  it('does not claim a row works when nothing says so', () => {
    expect(statusOf({}, undefined)).toEqual({ status: 'unchecked' });
    expect(statusOf({ status_ok: true }, undefined)).toEqual({ status: 'unchecked' });
    expect(statusOf({ status_ok: true }, { status: 'ok' })).toEqual({ status: 'ready' });
    expect(statusOf({ status_ok: true }, { status: 'checking' })).toEqual({ status: 'checking' });
    expect(statusOf({ status_ok: true }, { status: 'unsupported' })).toEqual({ status: 'unchecked' });
  });
});

describe('the provider a model names', () => {
  it('reads the title from the reference object, the older spelling, or a bare string', () => {
    expect(providerRefOf({ ai_credentials: { elitea_title: 'a', private: false } })).toBe('a');
    expect(providerRefOf({ ai_credentials: { alita_title: 'b' } })).toBe('b');
    expect(providerRefOf({ ai_credentials: 'c' })).toBe('c');
    expect(providerRefOf({ ai_credentials: null })).toBe('');
    expect(providerRefOf({})).toBe('');
  });
});

describe('buildPageModel', () => {
  const sections = {
    ai_credentials: [provider('p1', 'main_openai')],
    llm: [model('m1', 'gpt-4o', 'main_openai', { data: { name: 'gpt-4o', high_tier: true, ai_credentials: { elitea_title: 'main_openai' } } })],
    embedding: [model('e1', 'embed-1', 'main_openai', { section: 'embedding' })],
  };

  it('marks the default by model name and owner, and the tiers', () => {
    const { models } = buildPageModel(input({ configurationsBySection: sections, defaultValues: { llm: `gpt-4o<<>>${PROJECT}` } }));
    const gpt = models.find((row) => row.id === 'm1');
    expect(gpt?.isDefault).toBe(true);
    expect(gpt?.tiers).toEqual(['high']);
    expect(models.find((row) => row.id === 'e1')?.isDefault).toBe(false);
  });

  it('marks a model that is the only one of its purpose', () => {
    const { models } = buildPageModel(input({ configurationsBySection: sections }));
    expect(models.every((row) => row.onlyOfPurpose)).toBe(true);
    const two = buildPageModel(input({ configurationsBySection: { ...sections, llm: [...sections.llm, model('m2', 'o3', 'main_openai')] } }));
    expect(two.models.find((row) => row.id === 'm1')?.onlyOfPurpose).toBe(false);
  });

  it('says why a row is read-only: permission for an own row, origin for any other', () => {
    const rows = buildPageModel(
      input({
        canEdit: false,
        configurationsBySection: {
          ai_credentials: [provider('p1', 'mine'), provider('p2', 'theirs', { project_id: OTHER }), provider('p3', 'platform', { project_id: PUBLIC })],
        },
      }),
    ).providers;
    expect(rows.map((row) => [row.name, row.editable, row.readOnlyReason, row.origin])).toEqual([
      ['mine', false, 'permission', 'own'],
      ['theirs', false, 'origin', 'shared'],
      ['platform', false, 'origin', 'platform'],
    ]);
    const editor = buildPageModel(input({ configurationsBySection: { ai_credentials: [provider('p1', 'mine')] } })).providers[0];
    expect(editor?.editable).toBe(true);
    expect(editor?.readOnlyReason).toBeUndefined();
  });

  it('shows only the host of a provider address', () => {
    const [row] = buildPageModel(input({ configurationsBySection: { ai_credentials: [provider('p1', 'x', { data: { api_base: 'https://user:secret@api.example.test/v1?k=1' } })] } })).providers;
    expect(row?.endpoint).toBe('api.example.test');
  });

  it('carries the capabilities of the catalogue model', () => {
    const { models } = buildPageModel(input({ configurationsBySection: sections, capabilitiesByModel: new Map([[`gpt-4o<<>>${PROJECT}`, ['vision']]]) }));
    expect(models.find((row) => row.id === 'm1')?.capabilities).toEqual(['vision']);
  });

  it('carries the model that holds the name of a model the gateway never uses', () => {
    const shadowed = new Map([[`gpt-4o<<>>${PROJECT}`, { name: 'gpt-4o-main', shared: true }]]);
    const { models } = buildPageModel(input({ configurationsBySection: sections, shadowedByModel: shadowed }));
    expect(models.find((row) => row.id === 'm1')?.shadowedBy).toEqual({ name: 'gpt-4o-main', shared: true });
  });

  it('leaves a model unmarked when the catalogue says nothing about it', () => {
    const { models } = buildPageModel(input({ configurationsBySection: sections }));
    expect(models.every((row) => row.shadowedBy === undefined)).toBe(true);
  });
});

describe('shadowedByKey', () => {
  it('keys each mark as the page keys a model, and skips the items that carry none', () => {
    const marks = shadowedByKey([
      { name: 'gpt-4o', project_id: PROJECT, shadowed_by: { name: 'gpt-4o-main', shared: false } },
      { name: 'gpt-4o-main', project_id: PROJECT },
      { name: 'other', project_id: PUBLIC, shadowed_by: { name: 'other-main', shared: false } },
    ]);
    expect([...marks.keys()]).toEqual([`gpt-4o<<>>${PROJECT}`, `other<<>>${PUBLIC}`]);
    expect(marks.get(`gpt-4o<<>>${PROJECT}`)).toEqual({ name: 'gpt-4o-main', shared: false });
  });
});

describe('shadowedByOf', () => {
  it('reads the model that holds the name', () => {
    expect(shadowedByOf({ shadowed_by: { name: 'gpt-4o', shared: false } })).toEqual({ name: 'gpt-4o', shared: false });
    expect(shadowedByOf({ shadowed_by: { name: 'gpt-4o', shared: true } })).toEqual({ name: 'gpt-4o', shared: true });
  });

  it('reads an older server, and anything that is not the shape, as nothing', () => {
    expect(shadowedByOf({})).toBeUndefined();
    expect(shadowedByOf({ shadowed_by: null })).toBeUndefined();
    expect(shadowedByOf({ shadowed_by: 'gpt-4o' })).toBeUndefined();
    expect(shadowedByOf({ shadowed_by: { shared: true } })).toBeUndefined();
    expect(shadowedByOf({ shadowed_by: { name: '  ', shared: true } })).toBeUndefined();
  });
});

describe('groupByProvider', () => {
  const sections = {
    ai_credentials: [provider('p1', 'zeta'), provider('p2', 'alpha'), provider('p3', 'empty_one')],
    llm: [
      model('m1', 'one', 'zeta'),
      model('m2', 'two', 'zeta', { status_ok: false }),
      model('m3', 'three', 'alpha'),
      model('m4', 'lost', null),
      model('m5', 'far', 'gone'),
    ],
    embedding: [model('e1', 'embed', 'alpha', { section: 'embedding' })],
  };
  const page = buildPageModel(input({ configurationsBySection: sections }));
  const all = { query: '', purpose: 'all' as const };

  it('lists providers that need attention first, then those with models, then those with none, and puts unlinked models last', () => {
    const groups = groupByProvider(page, all);
    expect(groups.map((group) => group.key)).toEqual(['p1', 'p2', 'p3', '', 'ref:gone']);
    expect(groups.find((group) => group.key === 'p3')?.models).toEqual([]);
  });

  it('puts the models that need attention first and counts them', () => {
    const zeta = groupByProvider(page, all).find((group) => group.key === 'p1');
    expect(zeta?.models.map((row) => row.name)).toEqual(['two', 'one']);
    expect(zeta?.needAttention).toBe(1);
  });

  it('filters by purpose and drops a provider with nothing of it', () => {
    const groups = groupByProvider(page, { query: '', purpose: 'embedding' });
    expect(groups.map((group) => group.key)).toEqual(['p2']);
    expect(groups[0]?.models.map((row) => row.name)).toEqual(['embed']);
  });

  it('finds a model by name, and a provider by its name with all of its models', () => {
    expect(groupByProvider(page, { query: 'three', purpose: 'all' }).map((group) => group.key)).toEqual(['p2']);
    const byProvider = groupByProvider(page, { query: 'ZETA', purpose: 'all' });
    expect(byProvider.map((group) => group.key)).toEqual(['p1']);
    expect(byProvider[0]?.models).toHaveLength(2);
    expect(groupByProvider(page, { query: 'empty_one', purpose: 'all' }).map((group) => group.key)).toEqual(['p3']);
    expect(groupByProvider(page, { query: 'nothing-like-this', purpose: 'all' })).toEqual([]);
  });

  it('resolves a model to the provider of its own project when titles repeat', () => {
    const twin = buildPageModel(
      input({
        configurationsBySection: {
          ai_credentials: [provider('far', 'same', { project_id: OTHER }), provider('near', 'same')],
          llm: [model('m1', 'x', 'same')],
        },
      }),
    );
    expect(groupByProvider(twin, all).find((group) => group.key === 'near')?.models).toHaveLength(1);
  });
});

describe('what removing costs', () => {
  it('names the default, the tier and the last model of a purpose', () => {
    const page = buildPageModel(
      input({
        configurationsBySection: { llm: [model('m1', 'only', null, { data: { name: 'only', low_tier: true } })] },
        defaultValues: { llm: `only<<>>${PROJECT}` },
      }),
    );
    const [only] = page.models;
    expect(only && modelRemovalImpact(only)).toEqual({ isDefault: true, isTier: true, isOnlyOfPurpose: true });
  });

  it('counts the models and defaults a provider takes with it', () => {
    const page = buildPageModel(
      input({
        configurationsBySection: { ai_credentials: [provider('p1', 'a')], llm: [model('m1', 'x', 'a'), model('m2', 'y', 'a')] },
        defaultValues: { llm: `x<<>>${PROJECT}` },
      }),
    );
    const group = groupByProvider(page, { query: '', purpose: 'all' })[0];
    expect(group && providerRemovalImpact(group)).toEqual({ models: 2, defaults: 1 });
  });
});
