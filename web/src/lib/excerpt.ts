/*
 * excerpt.ts — derive a meta description from a markdown body.
 *
 * Docs have no frontmatter description, so we take the first real paragraph
 * (skipping headings, HTML comments, generator markers, code fences and
 * blockquotes), strip inline markdown, and trim to a sensible length.
 */

const MAX = 160;

export function excerpt(markdown: string, fallback: string): string {
  const lines = markdown.replace(/\r\n/g, '\n').split('\n');
  let i = 0;

  // drop a leading frontmatter block, if any
  if (lines[0]?.trim() === '---') {
    const end = lines.indexOf('---', 1);
    if (end !== -1) i = end + 1;
  }

  const para: string[] = [];
  let inFence = false;
  for (; i < lines.length; i++) {
    const line = lines[i];
    const t = line.trim();
    if (/^(```|~~~)/.test(t)) { inFence = !inFence; continue; }
    if (inFence) continue;
    if (t === '') { if (para.length) break; else continue; }
    if (t.startsWith('#')) continue;              // heading
    if (t.startsWith('<!--')) continue;           // comment / gen marker
    if (t.startsWith('>')) continue;              // blockquote
    if (/^[-*+]\s/.test(t) || /^\d+\.\s/.test(t)) break; // a list — stop before it
    para.push(t);
  }

  const text = stripInline(para.join(' ')).replace(/\s+/g, ' ').trim();
  if (!text) return fallback;
  return text.length > MAX ? text.slice(0, text.lastIndexOf(' ', MAX - 1)).trimEnd() + '…' : text;
}

function stripInline(s: string): string {
  return s
    .replace(/!\[[^\]]*\]\([^)]*\)/g, '')        // images
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')     // links -> text
    .replace(/`([^`]+)`/g, '$1')                 // inline code
    .replace(/[*_]{1,3}([^*_]+)[*_]{1,3}/g, '$1')// bold / italic
    .replace(/^#+\s*/g, '');
}
