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

describe('markdownToPlainText keeps code and identifiers (issue 4336)', () => {
  it('leaves what is inside code alone', () => {
    expect(markdownToPlainText('```python\n# a comment\nx = a * b * c\n- not a list\n```\n\nCall `snake_case_name` and `a_b_c`.')).toBe(
      '# a comment\nx = a * b * c\n- not a list\n\nCall snake_case_name and a_b_c.',
    );
  });

  it('leaves identifiers and arithmetic in prose alone', () => {
    expect(markdownToPlainText('Use snake_case_name for 2*3*4 and a * b * c.')).toBe('Use snake_case_name for 2*3*4 and a * b * c.');
  });

  it('still removes emphasis at word edges and a link title', () => {
    expect(markdownToPlainText('*one* _two_ **three** [x](https://e.com "title")')).toBe('one two three x (https://e.com)');
  });
});
