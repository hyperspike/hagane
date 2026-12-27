/** Files the server renders as Markdown (internal/markup IsMarkdown). */
export function isMarkdown(path: string): boolean {
  return /\.(md|markdown|mdown|mkd|mkdn)$/i.test(path);
}

/** A Jupyter notebook, rendered by the server up to 10 MiB, whatever the blob view kept of its text. */
export function isNotebook(path: string): boolean {
  return /\.ipynb$/i.test(path);
}
