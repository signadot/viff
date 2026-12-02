import type { APIRoute } from 'astro';
import { getCollection } from 'astro:content';
import { slugForId, isLandingReadme } from '../lib/slug';

export interface SearchDoc {
  title: string;
  url: string;
  headings: string[];
}

// Strip the Markdown that can appear in a heading — links, inline code, emphasis —
// so the index holds plain text.
function plainText(markdown: string): string {
  return markdown
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1') // [text](url) -> text
    .replace(/[`*_#]/g, '')
    .trim();
}

// A small search index built at compile time from the docs collection.
export const GET: APIRoute = async () => {
  const entries = await getCollection('docs');
  const index: SearchDoc[] = entries
    .filter((entry) => !isLandingReadme(entry.id))
    .map((entry) => {
      const body = entry.body ?? '';
      const rawTitle = /^#\s+(.+)$/m.exec(body)?.[1];
      const title = rawTitle ? plainText(rawTitle) : entry.id;
      const headings = Array.from(body.matchAll(/^#{2,3}\s+(.+)$/gm)).map((match) =>
        plainText(match[1]),
      );
      return { title, url: `/${slugForId(entry.id)}/`, headings };
    })
    .sort((a, b) => a.title.localeCompare(b.title));

  return new Response(JSON.stringify(index), {
    headers: { 'Content-Type': 'application/json' },
  });
};
