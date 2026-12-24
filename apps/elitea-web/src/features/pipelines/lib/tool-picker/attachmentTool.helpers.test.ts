import { describe, expect, it } from 'vitest';

import { toPipelineToolEntries } from '../flowEditorVersionInputs.helpers';
import { toNodeToolRows } from './attachmentSeed.helpers';

import {
  buildApplicationAttachment,
  buildToolkitAttachment,
  getAttachmentPagePath,
  getToolkitAvailableTools,
  toObjectId,
  withApplicationVersion,
} from './attachmentTool.helpers';

describe('attachmentTool.helpers', () => {
  it('builds toolkit and MCP attachments preserving selected_tools as available_tools', () => {
    const attached = buildToolkitAttachment(
      {
        id: '00000007-0000-4000-8001-000000000000',
        type: 'github',
        name: 'GitHub',
        description: 'Repo access',
        settings: { selected_tools: ['list_issues', 'create_pr'] },
        author: { id: '00000009-0000-4000-8001-000000000000', name: 'Alice' },
      },
      { mcp: false, toolkitName: 'gh_main' },
    );

    expect(attached).toMatchObject({
      id: '00000007-0000-4000-8001-000000000000',
      type: 'github',
      name: 'GitHub',
      toolkit_name: 'gh_main',
      meta: { mcp: false },
      author_id: 9,
      settings: {
        selected_tools: ['list_issues', 'create_pr'],
        available_tools: ['list_issues', 'create_pr'],
      },
    });
    expect(getToolkitAvailableTools(attached)).toEqual(['list_issues', 'create_pr']);
  });

  it('builds application attachment and updates version cleanly', () => {
    const app = buildApplicationAttachment({
      id: '00000042-0000-4000-8001-000000000000',
      name: 'CodeReviewer',
      description: 'Reviews PRs',
      version_details: {
        id: '00000005-0000-4000-8001-000000000000',
        agent_type: 'classic',
        icon_meta: { icon_id: 'badge-a' },
        variables: [{ name: 'env', value: 'prod' }],
      },
    });

    expect(app).toMatchObject({
      type: 'application',
      name: 'CodeReviewer',
      agent_type: 'classic',
      settings: { application_id: '00000042-0000-4000-8001-000000000000', application_version_id: '00000005-0000-4000-8001-000000000000' },
      variables: [{ name: 'env', value: 'prod' }],
    });

    const updated = withApplicationVersion(app, { id: '00000006-0000-4000-8001-000000000000', icon_meta: { icon_id: 'badge-b' } });
    expect(updated.settings?.application_version_id).toBe('00000006-0000-4000-8001-000000000000');
    expect(updated.icon_meta).toEqual({ icon_id: 'badge-b' });
  });

  it('builds safe attachment page paths and rejects path-traversal/CRLF/encoded-slash ids', () => {
    expect(
      getAttachmentPagePath({
        type: 'application',
        agent_type: 'pipeline',
        settings: { application_id: '00000012-0000-4000-8001-000000000000', application_version_id: '00000034-0000-4000-8001-000000000000' },
      }),
    ).toBe('/pipelines/all/00000012-0000-4000-8001-000000000000/00000034-0000-4000-8001-000000000000');
    expect(
      getAttachmentPagePath({
        type: 'application',
        agent_type: 'classic',
        settings: { application_id: '00000012-0000-4000-8001-000000000000' },
      }),
    ).toBe('/agents/all/00000012-0000-4000-8001-000000000000');
    expect(getAttachmentPagePath({ id: '00000005-0000-4000-8001-000000000000', type: 'github' })).toBe('/toolkits/all/00000005-0000-4000-8001-000000000000');
    expect(getAttachmentPagePath({ id: '00000006-0000-4000-8001-000000000000', type: 'mcp', meta: { mcp: true } })).toBe('/mcps/all/00000006-0000-4000-8001-000000000000');

    // Security encoding checks: reject traversal, slashes, %2F, and CRLF
    expect(getAttachmentPagePath({ id: '../admin', type: 'github' })).toBeNull();
    expect(getAttachmentPagePath({ id: '5/../../etc', type: 'github' })).toBeNull();
    expect(getAttachmentPagePath({ id: '5%2Fadmin', type: 'github' })).toBeNull();
    expect(getAttachmentPagePath({ id: '5\r\nX-Injected: 1', type: 'github' })).toBeNull();
  });

  it('reads the GUID ids the contract serves (issue 4077)', () => {
    const app = buildApplicationAttachment({
      id: '00000042-0000-4000-8001-000000000000',
      name: 'Child',
      version_details: { id: '00000118-0000-4000-8001-000000000000', agent_type: 'classic' },
    });
    expect(app.settings).toEqual({ application_id: '00000042-0000-4000-8001-000000000000', application_version_id: '00000118-0000-4000-8001-000000000000' });
  });

  it('keeps a freshly picked agent\'s default version visible to the Agent node (issue 4077)', () => {
    const app = buildApplicationAttachment({ id: '00000042-0000-4000-8001-000000000000', name: 'Child', version_details: { id: '00000118-0000-4000-8001-000000000000' } });
    const [entry] = toPipelineToolEntries(toNodeToolRows([app]));
    expect(entry?.settings?.application_id).toBe('00000042-0000-4000-8001-000000000000');
    expect(entry?.settings?.application_version_id).toBe('00000118-0000-4000-8001-000000000000');
  });

  it('toObjectId rejects anything that is not an id', () => {
    expect(toObjectId('0F8FAD5B-D9CB-469F-A165-70867728950E')).toBe('0f8fad5b-d9cb-469f-a165-70867728950e');
    for (const bad of ['', '0', '00000007-0000-4000-8001-000000000000', '-1', '1.5', '00000007-0000-4000-8001-000000000000', 'abc', 0, 7, -3, 1.5, null, undefined, {}]) {
      expect(toObjectId(bad)).toBeUndefined();
    }
  });
});
