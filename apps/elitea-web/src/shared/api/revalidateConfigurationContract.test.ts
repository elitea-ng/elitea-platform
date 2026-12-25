/**
 * revalidateConfigurationContract.test.ts — `project_id` is a GUID on the
 * revalidate response.
 *
 * The route answers `POST /configurations/revalidate/{project_id}/{config_id}`
 * with the detail route's `Configuration` projection. Since contract 2.0 its
 * `project_id` is the project's GUID, and this test pins the generated schema
 * to that shape, so a regeneration that reverts it fails here rather than in
 * a browser.
 */
import { describe, expect, it } from 'vitest';

import { RevalidateConfiguration200 } from '@/shared/api/generated/model/revalidateConfiguration200.zod';

const row = {
  id: '00000009-0000-4000-8001-000000000000',
  uuid: '00000000-0000-4000-8000-000000000009',
  name: 'vllm_creds',
  type: 'vllm',
  section: 'ai_credentials',
  status_ok: true,
};

describe('RevalidateConfiguration200', () => {
  it('accepts the GUID project_id the server sends', () => {
    const parsed = RevalidateConfiguration200.parse({ ...row, project_id: '00000002-0000-4000-8001-000000000000' });

    expect(parsed.project_id).toBe('00000002-0000-4000-8001-000000000000');
  });

  it('refuses the number a version before 2.0 sent', () => {
    expect(() => RevalidateConfiguration200.parse({ ...row, project_id: 2 })).toThrow();
  });

  it('keeps project_id optional, because the projection omits nothing else here', () => {
    expect(RevalidateConfiguration200.parse(row).project_id).toBeUndefined();
  });
});
