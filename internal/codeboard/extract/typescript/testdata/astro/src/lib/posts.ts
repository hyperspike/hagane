export interface Post {
  slug: string;
  title: string;
}

export async function getPosts(): Promise<Post[]> {
  return [];
}

export function formatDate(d: Date): string {
  return d.toISOString();
}
