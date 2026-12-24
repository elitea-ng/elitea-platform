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
        id: 7,
        type: 'github',
        name: 'GitHub',
        description: 'Repo access',
        settings: { selected_tools: ['list_issues', 'create_pr'] },
        author: { id: 9, name: 'Alice' },
      },
      { mcp: false, toolkitName: 'gh_main' },
    );

    expect(attached).toMatchObject({
      id: 7,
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
      id: 42,
      name: 'CodeReviewer',
      description: 'Reviews PRs',
      version_details: {
        id: 5,
        agent_type: 'classic',
        icon_meta: { icon_id: 'badge-a' },
        variables: [{ name: 'env', value: 'prod' }],
      },
    });

    expect(app).toMatchObject({
      type: 'application',
      name: 'CodeReviewer',
      agent_type: 'classic',
      settings: { application_id: 42, application_version_id: 5 },
      variables: [{ name: 'env', value: 'prod' }],
    });

    const updated = withApplicationVersion(app, { id: 6, icon_meta: { icon_id: 'badge-b' } });
    expect(updated.settings?.application_version_id).toBe(6);
    expect(updated.icon_meta).toEqual({ icon_id: 'badge-b' });
  });

  it('builds safe attachment page paths and rejects path-traversal/CRLF/encoded-slash ids', () => {
    expect(
      getAttachmentPagePath({
        type: 'application',
        agent_type: 'pipeline',
        settings: { application_id: 12, application_version_id: 34 },
      }),
    ).toBe('/pipelines/all/12/34');
    expect(
      getAttachmentPagePath({
        type: 'application',
        agent_type: 'classic',
        settings: { application_id: 12 },
      }),
    ).toBe('/agents/all/12');
    expect(getAttachmentPagePath({ id: 5, type: 'github' })).toBe('/toolkits/all/5');
    expect(getAttachmentPagePath({ id: 6, type: 'mcp', meta: { mcp: true } })).toBe('/mcps/all/6');

    // Security encoding checks: reject traversal, slashes, %2F, and CRLF
    expect(getAttachmentPagePath({ id: '../admin', type: 'github' })).toBeNull();
    expect(getAttachmentPagePath({ id: '5/../../etc', type: 'github' })).toBeNull();
    expect(getAttachmentPagePath({ id: '5%2Fadmin', type: 'github' })).toBeNull();
    expect(getAttachmentPagePath({ id: '5\r\nX-Injected: 1', type: 'github' })).toBeNull();
  });

  it('reads the numeric-string ids the contract serves as positive integers (issue 4077)', () => {
    const app = buildApplicationAttachment({
      id: '42' as unknown as number,
      name: 'Child',
      version_details: { id: '118', agent_type: 'classic' },
    });
    expect(app.settings).toEqual({ application_id: 42, application_version_id: 118 });
  });

  it('keeps a freshly picked agent\'s default version visible to the Agent node (issue 4077)', () => {
    const app = buildApplicationAttachment({ id: 42, name: 'Child', version_details: { id: '118' } });
    const [entry] = toPipelineToolEntries(toNodeToolRows([app]));
    expect(entry?.settings?.application_id).toBe(42);
    expect(entry?.settings?.application_version_id).toBe(118);
  });

  it('toObjectId rejects anything that is not an id', () => {
    expect(toObjectId('7')).toBe(7);
    expect(toObjectId('0F8FAD5B-D9CB-469F-A165-70867728950E')).toBe('0f8fad5b-d9cb-469f-a165-70867728950e');
    expect(toObjectId(7)).toBe(7);
    for (const bad of ['', '0', '-1', '1.5', '07', 'abc', 0, -3, 1.5, null, undefined, {}]) {
      expect(toObjectId(bad)).toBeUndefined();
    }
  });
});
