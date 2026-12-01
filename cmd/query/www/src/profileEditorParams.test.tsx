import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  configureProfiles,
  ProfileSchemaSection,
  type ProfileSchema,
  type ProfileWizardDraft,
} from "@flanksource/clicky-ui/profiles";
import profileSchemaDocument from "../../../../schemas/profile.json";

// The library takes its schema from the host at boot, so this test has to do
// what main.tsx does before it can render anything from it.
configureProfiles({
  schema: profileSchemaDocument as unknown as ProfileSchema,
});

// Renders the real Parameters section against the committed schemas/profile.json,
// so a schema regenerated without the accordion hints — or a clicky-ui that stops
// honouring them — fails here rather than in someone's browser. Interaction
// (expand, add, reorder) is covered by clicky-ui's own accordion tests; what
// matters here is that OUR generated schema drives it.
const DRAFT = {
  profile: "Kubernetes Logs",
  params: [
    {
      name: "namespace",
      label: "Namespace",
      type: "string",
      role: "filter",
      required: true,
      field: "resource.k8s.namespace",
    },
    { name: "pod", label: "Pod prefix", type: "list" },
  ],
} as unknown as ProfileWizardDraft;

// A collapsed parameter row: its header toggles the panel it controls. The
// section heading's options menu also starts unexpanded, so a bare
// aria-expanded count would take it for a row.
const COLLAPSED_ROW = /aria-expanded="false" aria-controls="[^"]*-panel"/g;

function markup(draft: ProfileWizardDraft = DRAFT): string {
  return renderToStaticMarkup(
    <ProfileSchemaSection
      draft={draft}
      keys={["params"]}
      title="Parameters"
      description="Named values the profile query and filters accept at run time."
      idPrefix="profile-parameters"
      layout={{ mode: "stacked", valueMaxWidth: "none", help: "hover" }}
      onChange={vi.fn()}
    />,
  );
}

describe("profile editor — Parameters section", () => {
  it("collapses each parameter to one row instead of a stack of fields", () => {
    const html = markup();
    expect(html.match(COLLAPSED_ROW)).toHaveLength(2);
    // The ten per-parameter fields are not rendered at rest — the whole point.
    expect(html).not.toContain("Value rewrite");
  });

  it("identifies a row by label, role and the reference you would type", () => {
    const html = markup();
    expect(html).toContain("Namespace");
    expect(html).toContain("filters");
    expect(html).toContain("{{.params.namespace}}");
    expect(html).toContain("resource.k8s.namespace");
    expect(html).toContain('title="Required"');
  });

  it("gives each parameter type its own glyph tone", () => {
    const html = markup();
    // `string` is slate, `list` is indigo — written-out classes, so a composed
    // class name (which Tailwind would never emit) fails here.
    expect(html).toContain("bg-slate-100");
    expect(html).toContain("bg-indigo-100");
  });

  it("names the add row in the schema's own noun while parameters exist", () => {
    // clicky-ui no longer prints a "N parameters" line (the rows show the
    // count); the noun still labels the add row and the empty state.
    const html = markup();
    expect(html).toContain("Add parameter");
    expect(html).not.toContain("No parameters yet");
  });

  it("makes the add row the empty state when a profile has no parameters", () => {
    const html = markup({
      ...DRAFT,
      params: [],
    } as unknown as ProfileWizardDraft);
    expect(html.match(COLLAPSED_ROW)).toBeNull();
    expect(html).toContain("No parameters yet");
    expect(html).toContain("Add parameter");
    expect(html).toContain(
      "A parameter turns a fixed query into a reusable one",
    );
  });

  it("leaves shared non-parameter sections on their schema controls", () => {
    // ProfileSchemaSection is shared; presentation must come from the call site,
    // never a branch on `keys` inside the component.
    const html = renderToStaticMarkup(
      <ProfileSchemaSection
        draft={DRAFT}
        keys={["ignore"]}
        title="Advanced composition"
        description="Compose profiles."
        idPrefix="profile-advanced"
        onChange={vi.fn()}
      />,
    );
    expect(html).toContain("Advanced composition");
    expect(html).toContain("Ignore");
    expect(html).not.toContain("No parameters yet");
    expect(html).not.toContain("Add parameter");
  });
});
