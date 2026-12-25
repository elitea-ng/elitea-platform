/** Page counts and written pages from a run's steps (issue 3989), and the source the hero names. */
import { describe, expect, it } from 'vitest';

import { generationDefaults, generationParameters, generationSourceLabel, runPages } from './generationParameters';

const step = (page_progress?: unknown) => ({ metadata: page_progress === undefined ? undefined : { page_progress } });

describe('runPages', () => {
  it('reads the latest counts and every written page once, in order', () => {
    const steps = [
      step(),
      step({ total: 3, done: 0, failed: 0, title: undefined }),
      step({ total: 3, done: 1, failed: 0, title: 'Router' }),
      step({ total: 3, done: 2, failed: 1, title: 'Storage' }),
      step({ total: 3, done: 2, failed: 1, title: 'Router' }),
    ];
    expect(runPages(steps)).toEqual({ counts: { total: 3, done: 2, failed: 1 }, written: ['Router', 'Storage'] });
  });

  it('has no counts when the engine sends none', () => {
    expect(runPages([step(), step('not an object'), step({ done: 'x', total: 3, failed: 0 })])).toEqual({ counts: null, written: [] });
  });
});

describe('generationSourceLabel', () => {
  it('names the repository and branch', () => {
    expect(generationSourceLabel({ repository: 'acme/svc' }, { repository: 'acme/svc', branch: 'main' })).toEqual({
      source: 'acme/svc',
      branch: 'main',
    });
  });

  it('names a folder source and the settings branch', () => {
    expect(
      generationSourceLabel({ artifact_configuration: { bucket: 'docs', prefix: 'handbook' }, branch: 'dev' }, null),
    ).toEqual({ source: 'docs/handbook', branch: 'dev' });
  });

  it('names nothing it does not know', () => {
    expect(generationSourceLabel(undefined, null)).toBeNull();
  });
});

describe('the saved planner and skip-tests (issue 3994 L8)', () => {
  it('start the popover on what the settings form saved, else Clustering with tests skipped', () => {
    expect(generationDefaults({ planner_type: 'deepagents', exclude_tests: false })).toEqual({ planner: 'deepagents', excludeTests: false });
    expect(generationDefaults({ planner_mode: 'cluster' })).toEqual({ planner: 'cluster', excludeTests: true });
    expect(generationDefaults(undefined)).toEqual({ planner: 'cluster', excludeTests: true });
  });

  it('are left out of the configuration, so the run argument decides (a configured true would overrule false)', () => {
    const repo = generationParameters({ code_toolkit: '00000009-0000-4000-8001-000000000000', planner_type: 'deepagents', planner_mode: 'x', exclude_tests: true, branch: 'main' });
    expect(repo).toEqual({ code_toolkit: '00000009-0000-4000-8001-000000000000', branch: 'main' });
    const folder = generationParameters({ artifact_configuration: { bucket: 'docs', prefix: '' }, exclude_tests: true });
    expect(folder).toEqual({ artifact_configuration: { bucket: 'docs', prefix: '' } });
  });
});
