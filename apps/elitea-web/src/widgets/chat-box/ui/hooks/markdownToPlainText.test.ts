import { describe, expect, it } from 'vitest';

import { markdownToPlainText } from './markdownToPlainText';

describe('markdownToPlainText (issue 4336)', () => {
  it('drops the markup and keeps the words', () => {
    const markdown = '# Title\n\nSome **bold** and _italic_ with `code` and a [link](https://example.com).\n\n- one\n- two\n\n```js\nconst a = 1;\n```';
    expect(markdownToPlainText(markdown)).toBe(
      'Title\n\nSome bold and italic with code and a link (https://example.com).\n\n- one\n- two\n\nconst a = 1;',
    );
  });

  it('leaves plain text alone', () => {
    expect(markdownToPlainText('Just a sentence.')).toBe('Just a sentence.');
  });
});
