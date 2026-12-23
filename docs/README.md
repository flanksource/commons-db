# commons-db docs

An [Astro Starlight](https://starlight.astro.build) site with three guides: Connections, Query kinds and Recordstore.

```bash
cd docs
pnpm install
pnpm dev      # http://localhost:4321
pnpm build    # static site in dist/
pnpm linkcheck # every internal link and #anchor in dist/ resolves
```

Pages live in `src/content/docs/`. Each guide declares its own sidebar group in `src/sidebar/<guide>.mjs`, which `astro.config.mjs` imports.

## Diagrams

The diagrams follow the clicky docs site (`clicky/docs/site/diagrams`): each is a [facet](https://github.com/flanksource/facet) template in `diagrams/`, drawn with inline styles on the night palette in `diagrams/night.tsx` and the shared helpers in `diagrams/kit.tsx` (one `TONE` colour per guide). A template whose first line is `// @live` is rendered by `pnpm run render:diagrams` to a static `public/diagrams/<name>.html`, with its arrows baked in; `pnpm dev` and `pnpm build` render them first. Pass names to render a subset: `pnpm run render:diagrams recordstore-sqlite`. The rendered HTML is not committed. Rendering drives a local Chrome through `facet html --live`.

A page embeds one with the `Figure` component, which scales the diagram's fixed-width canvas to the column:

```mdx
import Figure from "../../../components/docs/Figure.astro";

<Figure name="recordstore-sqlite" width={1200} caption="A write holds the stream lock and runs in one transaction…" />
```

`width` must match the canvas width the template declares, and the caption is a full sentence; it is also the iframe's accessible title.

If `pnpm build` fails with `Named export 'parseCookie' not found … 'cookie' is a CommonJS module`, a stray `node_modules/cookie` in a parent directory, such as `~/node_modules`, is shadowing Astro's own. The prerender bundle imports `cookie` by bare name, and Node resolves it by walking up from `dist/`.
