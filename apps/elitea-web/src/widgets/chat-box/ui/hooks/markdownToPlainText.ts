/**
 * The plain-text form of a reply's markdown, for "Copy as plain text" (issue 4336): the words without the markup.
 * Code is set aside first and put back untouched, so a `# comment`, `a * b` or `snake_case_name` in it survives;
 * emphasis marks count only at word edges, so `2*3*4` and `snake_case_name` in prose survive too.
 */
export function markdownToPlainText(markdown: string): string {
  const kept: string[] = [];
  const keep = (text: string): string => {
    kept.push(text);
    return `\u0000${kept.length - 1}\u0000`;
  };
  return markdown
    .replace(/```[^\n]*\n([\s\S]*?)```/g, (_match, code: string) => keep(code.replace(/\n$/, '')))
    .replace(/`([^`\n]+)`/g, (_match, code: string) => keep(code))
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/\[([^\]]+)\]\(([^)\s]*)(?:\s+"[^"]*")?\)/g, '$1 ($2)')
    .replace(/^ {0,3}([-*_]\s*){3,}$/gm, '')
    .replace(/^ {0,3}#{1,6}\s+/gm, '')
    .replace(/^ {0,3}>\s?/gm, '')
    .replace(/^ {0,3}[*+]\s+/gm, '- ')
    .replace(/\*\*(?=\S)(.+?)(?<=\S)\*\*/g, '$1')
    .replace(/(?<!\w)__(?=\S)(.+?)(?<=\S)__(?!\w)/g, '$1')
    .replace(/(?<![\w*])\*(?=\S)([^*\n]+?)(?<=\S)\*(?![\w*])/g, '$1')
    .replace(/(?<![\w_])_(?=\S)([^_\n]+?)(?<=\S)_(?![\w_])/g, '$1')
    .replace(/\u0000(\d+)\u0000/g, (_match, index: string) => kept[Number(index)] ?? '')
    .trim();
}
