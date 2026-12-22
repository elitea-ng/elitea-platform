import { markdownToPlainText } from './plainText';

describe('markdownToPlainText (issue 4336)', () => {
  it('drops the markup and keeps the words', () => {
    expect(markdownToPlainText('# Title\n\nSome **bold** and `code` with a [link](https://example.com).\n\n- one\n- two')).toBe(
      'Title\n\nSome bold and code with a link (https://example.com).\n\n- one\n- two',
    );
  });
});
