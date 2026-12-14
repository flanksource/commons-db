import { useCallback, useEffect, useRef, useState } from 'react';

// facet renders a diagram at a fixed canvas width with its arrows baked in, so
// the page scales the whole iframe to the column rather than reflowing it.
//
// `src` is the already-resolved URL of a `facet html` render. Under a router or
// docs base path, resolve it at the call site (Rspress: withBase('/diagrams/x.html')).
// `width` is the canvas width the diagram template declares.
export function DiagramFrame({ src, width, title }: { src: string; width: number; title: string }) {
  const wrapperRef = useRef<HTMLDivElement>(null);
  const frameRef = useRef<HTMLIFrameElement>(null);
  const [scale, setScale] = useState(1);
  const [height, setHeight] = useState(0);

  useEffect(() => {
    const wrapper = wrapperRef.current;
    if (!wrapper) return;
    const observer = new ResizeObserver(([entry]) => setScale(Math.min(1, entry!.contentRect.width / width)));
    observer.observe(wrapper);
    return () => observer.disconnect();
  }, [width]);

  const measure = useCallback(() => {
    const document = frameRef.current?.contentDocument;
    const root = document?.getElementById('facet-root');
    if (!document?.body || !root) throw new Error(`diagram ${src} has no #facet-root; re-render it with facet html`);
    document.body.style.margin = '0';
    setHeight(Math.ceil(root.getBoundingClientRect().height));
  }, [src]);

  // A statically rendered page can finish loading the iframe before React
  // hydrates and attaches onLoad, so measure now if it is already complete.
  useEffect(() => {
    if (frameRef.current?.contentDocument?.readyState === 'complete' && frameRef.current.contentDocument.body?.childElementCount) {
      measure();
    }
  }, [measure]);

  return (
    <div ref={wrapperRef} style={{ width: '100%', overflow: 'hidden', borderRadius: 16, border: '1px solid #2a3354', height: height * scale || undefined }}>
      <iframe
        ref={frameRef}
        src={src}
        title={title}
        sandbox="allow-same-origin"
        onLoad={measure}
        scrolling="no"
        style={{ display: 'block', border: 0, maxWidth: 'none', width, height: height || 600, transform: `scale(${scale})`, transformOrigin: '0 0' }}
      />
    </div>
  );
}
