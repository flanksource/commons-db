package commands_test

import (
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/cmd/query/internal/commands"
	"github.com/flanksource/commons-db/plugin/datasource"
	"github.com/flanksource/commons-db/plugin/datasource/datasourcetest"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"
)

var _ = ginkgo.Describe("projections apply of a data source plugin's rows", func() {
	apply := func(mode string) ([]map[string]string, error) {
		dir := ginkgo.GinkgoT().TempDir()
		write := func(name, content string) string {
			path := filepath.Join(dir, name)
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
			return path
		}
		Expect(datasourcetest.Install(dir, "fake", "TestCommands", mode)).To(Succeed())
		ginkgo.GinkgoT().Setenv(datasource.DirVariable, dir)
		write("profiles/items.yaml", "profile: items\nprovider:\n  type: fake\nquery: SELECT name FROM items WHERE min = {{.params.least}}\nparams:\n  - {name: least, type: number}\ncolumns:\n  - {name: name, type: string}\n")
		target := write("target.yaml", "entries: []\n")
		manifest := write("projections.yaml", "apiVersion: projections.flanksource.com/v1alpha1\nkind: Projection\nmetadata: {name: items}\nspec:\n  source:\n    query:\n      profile:\n        name: items\n        all: true\n        params: {least: '3'}\n  target: {path: target.yaml, select: '$.entries[*]'}\n  match: [source.name == target.id]\n  set:\n    $.id: {value: source.name}\n")

		root, err := commands.New(commands.Options{Args: []string{"--config-dir", dir, "--profiles-dir", filepath.Join(dir, "profiles"), "--db=", "projections", "apply", manifest, "--no-progress"}, Stdout: ginkgo.GinkgoWriter, Stderr: ginkgo.GinkgoWriter, BuildInfo: commands.BuildInfo{Version: "dev", Commit: "unknown", Date: "unknown"}})
		Expect(err).NotTo(HaveOccurred())
		executeErr := root.Execute()
		var written struct {
			Entries []map[string]string `json:"entries"`
		}
		body, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(yaml.Unmarshal(body, &written)).To(Succeed())
		return written.Entries, executeErr
	}

	ginkgo.It("writes them, with a parameter bound in the profile's SQL", func() {
		entries, err := apply("warning")
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(Equal([]map[string]string{{"id": "item-3"}, {"id": "item-4"}}))
	})

	ginkgo.It("writes nothing from a truncated read", func() {
		entries, err := apply("partial")
		Expect(err).To(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
})
