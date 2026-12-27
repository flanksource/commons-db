import { defineConfig } from "astro/config";
import starlight from "@astrojs/starlight";
import react from "@astrojs/react";
import connections from "./src/sidebar/connections.mjs";
import query from "./src/sidebar/query.mjs";
import recordstore from "./src/sidebar/recordstore.mjs";

export default defineConfig({
  integrations: [
    react(),
    starlight({
      customCss: ["./src/styles/layout.css"],
      title: "commons-db",
      description: "Connections, query kinds and record streams for Flanksource Go apps.",
      social: [{ icon: "github", label: "GitHub", href: "https://github.com/flanksource/commons-db" }],
      editLink: { baseUrl: "https://github.com/flanksource/commons-db/edit/main/docs/" },
      sidebar: [
        {
          label: "Start here",
          items: [
            { label: "Introduction", slug: "index" },
            { label: "Consuming commons-db", slug: "start/consuming" },
            { label: "Tutorial: capture and serve a stream", slug: "start/tutorial" },
          ],
        },
        connections,
        query,
        recordstore,
      ],
    }),
  ],
});
