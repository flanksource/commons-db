// Sidebar for the Connections guide: src/content/docs/connections/. The two
// guide pages come first, then one page per connection type, ordered by each
// page's sidebar.order.
export default {
  label: "Connections",
  items: [
    { slug: "connections/overview" },
    { slug: "connections/resolution" },
    { label: "Connection types", items: [{ autogenerate: { directory: "connections/types" } }] },
  ],
};
