import { describe, expect, it } from 'vitest';

import { extractToolArtifactRefs } from './toolArtifactRefs';

// The exact text the native worker's Artifact `create_file` returns
// (`written_file_answer` in libs/rust/agent-runtime/src/toolkits/families/artifact/tools.rs):
// the SDK's `json.dumps` shape, with Python's separators.
const CREATE_FILE_OUTPUT =
  '{"filepath": "/qa5-bucket/qa5-note.md", "filename": "qa5-note.md", "bucket": "qa5-bucket", "message": "File \'qa5-note.md\' created successfully"}';

// What it returned before #3376: prose with no `filepath` key.
const OLD_CREATE_FILE_OUTPUT =
  'File created successfully at /qa5-bucket/qa5-note.md (11 bytes). Tell the user by that path.';

describe('extractToolArtifactRefs', () => {
  it('finds the file an Artifact create_file made from its real output (#3376)', () => {
    const refs = extractToolArtifactRefs(CREATE_FILE_OUTPUT);
    expect(refs).toHaveLength(1);
    expect(refs[0]).toMatchObject({
      key: 'qa5-bucket/qa5-note.md',
      label: 'qa5-note.md',
      filepath: '/qa5-bucket/qa5-note.md',
      bucket: 'qa5-bucket',
      filePath: 'qa5-note.md',
      isHtml: false,
    });
  });

  it('finds nothing in the prose create_file used to return', () => {
    expect(extractToolArtifactRefs(OLD_CREATE_FILE_OUTPUT)).toEqual([]);
  });
});
