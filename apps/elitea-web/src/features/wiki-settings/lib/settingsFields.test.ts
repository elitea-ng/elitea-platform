/**
 * The settings form's six fields (issue 3994 L8): read from the document
 * under whichever alias is in effect, and written back under that same name.
 */
import { describe, expect, it } from 'vitest';

import { fieldKeys, readCommonSettings, writeCommonSetting } from './settingsFields';

describe('readCommonSettings', () => {
  it('reads every field from its plain name', () => {
    expect(
      readCommonSettings({
        repository: 'acme/svc',
        branch: 'main',
        llm_model: 'gpt-5-mini',
        embedding_model: 'text-embedding-3-small',
        planner_type: 'deepagents',
        exclude_tests: false,
      }),
    ).toEqual({
      repository: 'acme/svc',
      branch: 'main',
      llmModel: 'gpt-5-mini',
      embeddingModel: 'text-embedding-3-small',
      planner: 'deepagents',
      skipTests: false,
    });
  });

  it('reads the alias the identity readers use first, skipping empty ones', () => {
    const values = readCommonSettings({
      github_repository: 'acme/first',
      repository: 'acme/second',
      active_branch: '',
      base_branch: 'develop',
      branch: 'main',
      toolkit_configuration_llm_model: 'legacy-model',
      planner_mode: 'cluster',
      planner_type: 'deepagents',
    });
    expect(values).toMatchObject({ repository: 'acme/first', branch: 'develop', llmModel: 'legacy-model', planner: 'cluster' });
  });

  it('marks what the form cannot show: an object embedding model, an unknown planner, no skip-tests', () => {
    expect(readCommonSettings({ embedding_model: { model_name: 'x' }, planner_type: 'other' })).toEqual({
      repository: '',
      branch: '',
      llmModel: '',
      embeddingModel: null,
      planner: '',
      skipTests: null,
    });
  });
});

describe('writeCommonSetting', () => {
  it('writes under the alias in effect, so the change is the one that counts', () => {
    expect(writeCommonSetting({ github_repository: 'acme/old', other: 1 }, 'repository', 'acme/new')).toEqual({
      github_repository: 'acme/new',
      other: 1,
    });
    expect(writeCommonSetting({ active_branch: 'main' }, 'branch', 'dev')).toEqual({ active_branch: 'dev' });
  });

  it('writes a field no alias holds under its plain name', () => {
    expect(writeCommonSetting({}, 'branch', 'main')).toEqual({ branch: 'main' });
    expect(writeCommonSetting({}, 'llmModel', 'm')).toEqual({ llm_model: 'm' });
    expect(writeCommonSetting({}, 'planner', 'cluster')).toEqual({ planner_type: 'cluster' });
    expect(writeCommonSetting({}, 'skipTests', false)).toEqual({ exclude_tests: false });
  });

  it('removes the key in effect when a field is cleared, and leaves the input untouched', () => {
    const settings = { repository: 'acme/svc', llm_model: 'm' };
    expect(writeCommonSetting(settings, 'repository', '')).toEqual({ llm_model: 'm' });
    expect(writeCommonSetting(settings, 'llmModel', null)).toEqual({ repository: 'acme/svc' });
    expect(settings).toEqual({ repository: 'acme/svc', llm_model: 'm' });
  });
});

describe('fieldKeys and the preferred key', () => {
  it('names the key each field is in effect under', () => {
    expect(fieldKeys({ github_repository: 'a/b', active_branch: 'x', llm_model: '' })).toEqual({
      repository: 'github_repository',
      branch: 'active_branch',
      llmModel: null,
      embeddingModel: null,
      planner: null,
      skipTests: null,
    });
  });

  it('writes an emptied field back under the key it had, not the plain one', () => {
    expect(writeCommonSetting({}, 'repository', 'acme/new', 'github_repository')).toEqual({ github_repository: 'acme/new' });
    // A key in effect now still wins over the preferred one.
    expect(writeCommonSetting({ repository: 'a' }, 'repository', 'b', 'github_repository')).toEqual({ repository: 'b' });
  });
});
