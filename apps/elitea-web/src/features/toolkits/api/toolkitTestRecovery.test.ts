import { afterEach, expect, it } from 'vitest';
import { clearNamespace, createStorage } from '@/shared/lib/storage';
import { forgetToolkitTest, recalledToolkitTest, rememberToolkitTest } from './toolkitTestRecovery';

afterEach(() => { createStorage('session').remove('toolkits.pendingTest'); });
it('isolates toolkit context, validates identities, and participates in logout cleanup', () => {
  rememberToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000', 'execution-1');
  expect(recalledToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000')).toEqual({ taskId: 'execution-1' });
  expect(recalledToolkitTest('8', '00000019-0000-4000-8001-000000000000')).toBeUndefined();
  forgetToolkitTest('8', '00000019-0000-4000-8001-000000000000');
  expect(recalledToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000')).toEqual({ taskId: 'execution-1' });
  clearNamespace();
  expect(recalledToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000')).toBeUndefined();
  rememberToolkitTest(undefined, '00000019-0000-4000-8001-000000000000', 'execution-1');
  expect(createStorage('session').get('toolkits.pendingTest')).toBeNull();
});
it('ignores corrupt persisted state', () => {
  createStorage('session').setJSON('toolkits.pendingTest', { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000019-0000-4000-8001-000000000000', taskId: '../../wrong' });
  expect(recalledToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000')).toBeUndefined();
});

it('keeps a request receipt without arguments and reads old execution receipts', () => {
  rememberToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000', 'request-1', 'request');
  expect(recalledToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000')).toEqual({ taskId: 'request-1', lookup: 'request' });
  expect(JSON.parse(createStorage('session').get('toolkits.pendingTest') ?? '{}')).toEqual({ projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000019-0000-4000-8001-000000000000', taskId: 'request-1', lookup: 'request' });
  createStorage('session').setJSON('toolkits.pendingTest', { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000019-0000-4000-8001-000000000000', taskId: 'execution-1' });
  expect(recalledToolkitTest('00000007-0000-4000-8001-000000000000', '00000019-0000-4000-8001-000000000000')).toEqual({ taskId: 'execution-1' });
});
