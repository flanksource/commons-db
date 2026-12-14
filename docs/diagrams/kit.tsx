// Helpers every docs diagram shares, on the night palette in night.tsx. Ported
// from clicky's cache-kit.tsx. One colour per guide, so a diagram reads as
// belonging to its section.
import type { CSSProperties, ReactNode } from 'react';
import { MONO, NIGHT } from './night';

export const TONE = {
  connection: '#38bdf8',
  query: NIGHT.orange,
  store: NIGHT.green,
  contract: NIGHT.purple,
  external: '#f472b6',
  muted: NIGHT.muted,
};

export const flow = (color: string) => ({ color, strokeWidth: 2, dashness: { animation: 1 } });
export const link = (color: string) => ({ color, strokeWidth: 1.5 });

// Mono is one line of code or a key pattern.
export function Mono({ children, color = NIGHT.text, size = 13 }: { children: ReactNode; color?: string; size?: number }) {
  return <div style={{ fontFamily: MONO, fontVariantLigatures: 'none', fontSize: size, lineHeight: 1.5, color, whiteSpace: 'pre' }}>{children}</div>;
}

// Code is inline code within a line of prose.
export function Code({ children, color = NIGHT.text }: { children: ReactNode; color?: string }) {
  return <span style={{ fontFamily: MONO, fontVariantLigatures: 'none', fontSize: 12, color, whiteSpace: 'nowrap' }}>{children}</span>;
}

// Field is one row of a data structure: a name, its type or value, and a note.
export function Field({ name, type, note, color = NIGHT.text }: { name: string; type?: string; note?: string; color?: string }) {
  return (
    <div style={{ display: 'flex', alignItems: 'baseline', gap: 10, padding: '5px 0', borderTop: `1px solid ${NIGHT.edge}` }}>
      <span style={{ fontFamily: MONO, fontVariantLigatures: 'none', fontSize: 13, color, whiteSpace: 'pre' }}>{name}</span>
      {type && <span style={{ fontFamily: MONO, fontSize: 12, color: NIGHT.muted, whiteSpace: 'nowrap' }}>{type}</span>}
      {note && <span style={{ marginLeft: 'auto', paddingLeft: 12, fontSize: 12, color: NIGHT.muted, textAlign: 'right' }}>{note}</span>}
    </div>
  );
}

export function Fields({ children }: { children: ReactNode }) {
  return <div style={{ marginTop: 12 }}>{children}</div>;
}

// Step is a numbered badge for a flow's ordered steps.
export function Step({ n, color }: { n: number | string; color: string }) {
  return (
    <span
      style={{
        display: 'inline-flex',
        flexShrink: 0,
        alignItems: 'center',
        justifyContent: 'center',
        width: 24,
        height: 24,
        borderRadius: 999,
        backgroundColor: color,
        color: NIGHT.bg,
        fontFamily: MONO,
        fontSize: 12,
        fontWeight: 700,
      }}
    >
      {n}
    </span>
  );
}

// StepLine is one numbered step with its text.
export function StepLine({ n, color, children }: { n: number | string; color: string; children: ReactNode }) {
  return (
    <div style={{ display: 'flex', alignItems: 'flex-start', gap: 10, marginTop: 10 }}>
      <Step n={n} color={color} />
      <div style={{ fontSize: 14, lineHeight: 1.45, color: NIGHT.text }}>{children}</div>
    </div>
  );
}

// Band is a labelled horizontal tier that frames a row of cards.
export function Band({ label, color, children, style }: { label: string; color: string; children: ReactNode; style?: CSSProperties }) {
  return (
    <div style={{ position: 'relative', padding: '30px 24px 24px', borderRadius: 18, border: `1px dashed ${color}66`, ...style }}>
      <span
        style={{
          position: 'absolute',
          top: -10,
          left: 20,
          padding: '0 8px',
          backgroundColor: NIGHT.bg,
          color,
          fontFamily: MONO,
          fontSize: 12,
          fontWeight: 600,
          letterSpacing: '0.14em',
          textTransform: 'uppercase',
        }}
      >
        {label}
      </span>
      {children}
    </div>
  );
}

// EdgeLabel is an arrow label on a background, so the line does not strike it.
export function EdgeLabel({ children, color = NIGHT.muted }: { children: ReactNode; color?: string }) {
  return (
    <span style={{ padding: '1px 6px', borderRadius: 4, backgroundColor: NIGHT.bg, fontFamily: MONO, fontSize: 12, color, whiteSpace: 'nowrap' }}>
      {children}
    </span>
  );
}

// Note is a small muted caption.
export function Note({ children, style }: { children: ReactNode; style?: CSSProperties }) {
  return <div style={{ fontSize: 13, lineHeight: 1.45, color: NIGHT.muted, ...style }}>{children}</div>;
}
