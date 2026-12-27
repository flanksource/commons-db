// Night palette and card helpers shared by every docs diagram, ported from the
// clicky docs site (clicky/docs/site/diagrams/night.tsx) so both sites look alike.
// Layout is inline styles: facet's consumer build does not generate a template's
// own Tailwind classes.
import type { CSSProperties, ReactNode } from 'react';

export const NIGHT = {
  bg: '#0b1023',
  grid: 'rgba(148,163,184,0.07)',
  card: '#151b33',
  hub: '#11173a',
  edge: '#2a3354',
  text: '#f8fafc',
  muted: '#94a3b8',
  rail: '#6366f1',
  green: '#4ade80',
  purple: '#a78bfa',
  orange: '#fb923c',
};

export const MONO = '"Fira Code", "JetBrains Mono", ui-monospace, monospace';
export const SANS = '"Inter Variable", Inter, ui-sans-serif, system-ui, sans-serif';

export const row = (gap: number): CSSProperties => ({ display: 'flex', alignItems: 'center', gap });
export const column = (gap: number): CSSProperties => ({ display: 'flex', flexDirection: 'column', gap });

export const canvas = (width: number, padding: string): CSSProperties => ({
  width,
  padding,
  boxSizing: 'border-box',
  backgroundColor: NIGHT.bg,
  backgroundImage: `linear-gradient(${NIGHT.grid} 1px, transparent 1px), linear-gradient(90deg, ${NIGHT.grid} 1px, transparent 1px)`,
  backgroundSize: '28px 28px',
  fontFamily: SANS,
});

export const hubStyle: CSSProperties = {
  ...column(12),
  alignItems: 'center',
  padding: '26px 20px',
  borderRadius: 18,
  border: `2px solid ${NIGHT.rail}`,
  backgroundColor: NIGHT.hub,
  boxShadow: `0 0 56px ${NIGHT.rail}55`,
};

export function Card({
  id,
  label,
  color,
  width,
  labelSize = 12,
  children,
}: {
  id: string;
  label: string;
  color: string;
  width: number;
  labelSize?: number;
  children: ReactNode;
}) {
  return (
    <div id={id} style={{ position: 'relative', width, padding: '26px 20px 20px', boxSizing: 'border-box', borderRadius: 14, border: `1px solid ${NIGHT.edge}`, backgroundColor: NIGHT.card }}>
      <span
        style={{
          position: 'absolute',
          top: -Math.round(labelSize * 0.8),
          left: 14,
          padding: '0 6px',
          borderRadius: 4,
          backgroundColor: NIGHT.bg,
          color,
          fontFamily: MONO,
          fontSize: labelSize,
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

export function IconTile({ color, brand, size = 40, children }: { color: string; brand?: boolean; size?: number; children: ReactNode }) {
  return (
    <span
      style={{
        display: 'flex',
        flexShrink: 0,
        alignItems: 'center',
        justifyContent: 'center',
        width: size,
        height: size,
        borderRadius: 9,
        backgroundColor: brand ? NIGHT.text : color,
        color: NIGHT.bg,
      }}
    >
      {children}
    </span>
  );
}

export function Title({ children, size = 19 }: { children: ReactNode; size?: number }) {
  return <div style={{ fontSize: size, fontWeight: 600, color: NIGHT.text }}>{children}</div>;
}

export function Line({ children, size = 14 }: { children: ReactNode; size?: number }) {
  return <div style={{ marginTop: 10, fontSize: size, lineHeight: 1.45, textWrap: 'balance', color: NIGHT.muted }}>{children}</div>;
}

export function Chip({ children, color = NIGHT.muted }: { children: ReactNode; color?: string }) {
  return (
    <span style={{ padding: '3px 9px', borderRadius: 999, border: `1px solid ${NIGHT.edge}`, fontFamily: MONO, fontSize: 12, color, whiteSpace: 'nowrap' }}>
      {children}
    </span>
  );
}

export function Chips({ children }: { children: ReactNode }) {
  return <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginTop: 12 }}>{children}</div>;
}

export const ICON: CSSProperties = { width: 24, height: 24 };
