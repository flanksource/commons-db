import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { ConnectionFilterView } from "./connectionFilter";
import { connectionFilterOptions } from "./profileConnectionFilter";

describe("connectionFilterOptions", () => {
  it("offers each stored connection once under the reference profiles use, sorted by it", () => {
    expect(
      connectionFilterOptions([
        { name: "OS", namespace: "", type: "opensearch" },
        { name: "k3s", namespace: "oipa", type: "kubernetes" },
        { name: "OS", namespace: "", type: "opensearch", layer: "global" },
        { name: "gavel", type: "postgres" },
      ]),
    ).toEqual([
      { value: "connection://gavel", label: "gavel", description: "postgres" },
      { value: "connection://oipa/k3s", label: "oipa/k3s", description: "kubernetes" },
      { value: "connection://OS", label: "OS", description: "opensearch" },
    ]);
  });
});

describe("ConnectionFilterView", () => {
  const options = [
    { value: "connection://OS", label: "OS", description: "opensearch" },
    { value: "connection://gavel", label: "gavel", description: "postgres" },
  ];
  const render = (selected: string[]) =>
    renderToStaticMarkup(
      <QueryClientProvider client={new QueryClient()}>
        <ConnectionFilterView
          options={options}
          selected={selected}
          onChange={() => undefined}
        />
      </QueryClientProvider>,
    );

  it("shows no note about the profiles an active filter hides", () => {
    expect(render(["connection://OS"])).not.toContain("without a connection");
  });

  it("reads as an unfiltered list while nothing is selected", () => {
    expect(render([])).toContain("All connections");
  });

  it("names the selected connections on the trigger", () => {
    const html = render(["connection://OS", "connection://gavel"]);
    expect(html).toContain("OS, gavel");
    expect(html).not.toContain("All connections");
  });
});
