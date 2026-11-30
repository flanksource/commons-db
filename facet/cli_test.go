package facet_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/commons-db/facet"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// fakeFacet behaves like the facet CLI's output handling: -o is a file path
// whose directory receives "<name>.<format>". It writes its working directory,
// its arguments and the data it was handed into that file, so the render result
// is a transcript of the invocation.
const fakeFacet = `#!/bin/sh
prev=""; out=""; data=""
for a in "$@"; do
  [ "$prev" = "-o" ] && out="$a"
  [ "$prev" = "--data" ] && data="$a"
  prev="$a"
done
{ pwd -P; for a in "$@"; do echo "$a"; done; echo "---"; cat "$data"; } > "$out"
echo "sibling" > "$(dirname "$out")/extra.js"
`

type invocation struct {
	dir  string
	args []string
	data string
}

func installFakeFacet(script string) {
	bin := GinkgoT().TempDir()
	Expect(os.WriteFile(filepath.Join(bin, "facet"), []byte(script), 0o700)).To(Succeed())
	GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func parseInvocation(transcript []byte) invocation {
	head, data, found := strings.Cut(string(transcript), "---\n")
	Expect(found).To(BeTrue(), "transcript: %s", transcript)
	lines := strings.Split(strings.TrimSuffix(head, "\n"), "\n")
	return invocation{dir: lines[0], args: lines[1:], data: strings.TrimSpace(data)}
}

var _ = Describe("RenderCLI", func() {
	var srcDir string

	BeforeEach(func() {
		srcDir = templateDir()
		installFakeFacet(fakeFacet)
	})

	It("runs `facet <format> <entry>` in the template directory with runtime and option flags", func() {
		rendered, err := facet.RenderCLI(context.Background(), facet.Request{
			SrcDir: srcDir, Entry: "Report.tsx", Format: "pdf", Runtime: "report@1.2.0",
			Data: map[string]any{"title": "Nightly"},
			Options: map[string]any{
				"fontSize":   11,
				"inline":     true,
				"noValidate": false,
				"allow":      []string{"tier=Public", "tier=Customer"},
				"css_scope":  "acme",
			},
		})
		Expect(err).ToNot(HaveOccurred())

		got := parseInvocation(rendered)
		wantDir, err := filepath.EvalSymlinks(srcDir)
		Expect(err).ToNot(HaveOccurred())
		Expect(got.dir).To(Equal(wantDir))
		Expect(got.data).To(MatchJSON(`{"title":"Nightly"}`))

		Expect(got.args[:2]).To(Equal([]string{"pdf", "Report.tsx"}))
		Expect(got.args[2]).To(Equal("--data"))
		Expect(got.args[4]).To(Equal("-o"))
		Expect(filepath.Ext(got.args[5])).To(Equal(".pdf"), "-o must name a file, or facet treats it as a directory")
		Expect(got.args[6:]).To(Equal([]string{
			"--runtime", "report@1.2.0",
			"--allow", "tier=Public", "--allow", "tier=Customer",
			"--css-scope", "acme",
			"--font-size", "11",
			"--inline",
		}))

		_, statErr := os.Stat(filepath.Dir(got.args[5]))
		Expect(os.IsNotExist(statErr)).To(BeTrue(), "the output directory and its sibling files are removed")
	})

	It("surfaces facet's own output when the render fails", func() {
		installFakeFacet("#!/bin/sh\necho 'template has no default export' >&2\nexit 3\n")
		_, err := facet.RenderCLI(context.Background(),
			facet.Request{SrcDir: srcDir, Entry: "Report.tsx", Format: "html"})
		Expect(err).To(MatchError(ContainSubstring("template has no default export")))
	})

	It("reports ErrRendererUnavailable when facet is not installed", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		_, err := facet.RenderCLI(context.Background(),
			facet.Request{SrcDir: srcDir, Entry: "Report.tsx", Format: "html"})
		Expect(err).To(MatchError(facet.ErrRendererUnavailable))
	})

	DescribeTable("rejects an invalid request without running facet",
		func(mutate func(*facet.Request), message string) {
			req := facet.Request{SrcDir: srcDir, Entry: "Report.tsx", Format: "png"}
			mutate(&req)
			_, err := facet.RenderCLI(context.Background(), req)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("unknown format", func(r *facet.Request) { r.Format = "docx" }, `format "docx"`),
		Entry("empty format", func(r *facet.Request) { r.Format = "" }, `format ""`),
		Entry("missing entry", func(r *facet.Request) { r.Entry = "" }, "entry"),
		Entry("missing template directory", func(r *facet.Request) { r.SrcDir = "" }, "template directory"),
		Entry("option shadowing a managed flag",
			func(r *facet.Request) { r.Options = map[string]any{"output": "elsewhere"} }, "output"),
		Entry("option with an unrenderable value",
			func(r *facet.Request) { r.Options = map[string]any{"theme": map[string]any{"a": 1}} }, "theme"),
	)
})
