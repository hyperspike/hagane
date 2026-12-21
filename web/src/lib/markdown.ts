/** Files the server renders as Markdown (internal/markup IsMarkdown). */
export function isMarkdown(path: string): boolean {
  return /\.(md|markdown|mdown|mkd|mkdn)$/i.test(path);
}
