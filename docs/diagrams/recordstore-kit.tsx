// Helpers the Recordstore guide's diagrams share, on top of night.tsx and
// kit.tsx. No `// @live` line: this file is imported, not rendered.
import type { CSSProperties, ReactNode } from 'react';
import { MONO, NIGHT } from './night';
import { TONE } from './kit';

// STORE is the guide's main colour; the rest mark what a card is.
export const STORE = TONE.store;
export const READ = TONE.query;
export const SHARED = TONE.connection;
export const CONTRACT = TONE.contract;
export const EXTERNAL = TONE.external;

export const WIDTH = 1200;

export const cols = (count: number, gap = 28): CSSProperties => ({ display: 'grid', gridTemplateColumns: `repeat(${count}, 1fr)`, gap });
export const stack = (gap: number): CSSProperties => ({ display: 'flex', flexDirection: 'column', gap });

// Facts is a short bulleted list of what a card holds or does.
export function Facts({ items, color = NIGHT.muted }: { items: ReactNode[]; color?: string }) {
  return (
    <ul style={{ margin: '12px 0 0', padding: 0, listStyle: 'none', display: 'flex', flexDirection: 'column', gap: 6 }}>
      {items.map((item, at) => (
        <li key={at} style={{ display: 'flex', gap: 8, fontSize: 14, lineHeight: 1.45, color }}>
          <span style={{ color: NIGHT.edge, flexShrink: 0 }}>•</span>
          <span>{item}</span>
        </li>
      ))}
    </ul>
  );
}

// Path is a file or key path, kept on one line.
export function Path({ children, color = NIGHT.text, size = 13 }: { children: ReactNode; color?: string; size?: number }) {
  return <div style={{ fontFamily: MONO, fontVariantLigatures: 'none', fontSize: size, lineHeight: 1.6, color, whiteSpace: 'pre' }}>{children}</div>;
}

// Tree is a short listing of paths with a note after each.
export function Tree({ rows, color = NIGHT.text }: { rows: Array<[string, string?]>; color?: string }) {
  return (
    <div style={{ marginTop: 12 }}>
      {rows.map(([path, note]) => (
        <div key={path} style={{ display: 'flex', alignItems: 'baseline', gap: 12, padding: '4px 0', borderTop: `1px solid ${NIGHT.edge}` }}>
          <Path color={color}>{path}</Path>
          {note && <span style={{ marginLeft: 'auto', fontSize: 12, color: NIGHT.muted, textAlign: 'right' }}>{note}</span>}
        </div>
      ))}
    </div>
  );
}
