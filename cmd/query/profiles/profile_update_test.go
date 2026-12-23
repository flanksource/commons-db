package profiles

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("profile updates", func() {
	var (
		ctx   context.Context
		store *FileStore
	)

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		store, err = NewFileStore(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
	})

	It("renames a profile and cascades imports without duplicates", func() {
		source := sampleProfile("Source Profile")
		dependent := sampleProfile("Dependent")
		dependent.Imports = []string{"Source Profile", "Other", "Source Profile"}
		Expect(store.Save(ctx, source)).To(Succeed())
		Expect(store.Save(ctx, dependent)).To(Succeed())

		renamed := source
		renamed.Name = "Renamed Profile"
		renamed.Query = "select renamed"
		Expect(store.Update(ctx, source.Name, renamed, profilestore.UpdateOptions{})).To(Succeed())

		_, err := store.Get(ctx, source.Name)
		Expect(err).To(HaveOccurred())
		Expect(store.Get(ctx, renamed.Name)).To(Equal(renamed))
		updatedDependent, err := store.Get(ctx, dependent.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(updatedDependent.Imports).To(Equal([]string{"Renamed Profile", "Other"}))
	})

	It("rejects a conflicting rename without changing either profile", func() {
		source := sampleProfile("Source")
		target := sampleProfile("Target")
		target.Query = "select target"
		Expect(store.Save(ctx, source)).To(Succeed())
		Expect(store.Save(ctx, target)).To(Succeed())

		replacement := source
		replacement.Name = target.Name
		replacement.Query = "select replacement"
		err := store.Update(ctx, source.Name, replacement, profilestore.UpdateOptions{})

		Expect(err).To(MatchError(ContainSubstring(ProfileNameConflictCode)))
		Expect(store.Get(ctx, source.Name)).To(Equal(source))
		Expect(store.Get(ctx, target.Name)).To(Equal(target))
	})

	It("replaces the destination only after explicit confirmation", func() {
		source := sampleProfile("Source")
		target := sampleProfile("Target")
		dependent := sampleProfile("Dependent")
		dependent.Imports = []string{"Source", "Target"}
		Expect(store.Save(ctx, source)).To(Succeed())
		Expect(store.Save(ctx, target)).To(Succeed())
		Expect(store.Save(ctx, dependent)).To(Succeed())

		replacement := source
		replacement.Name = target.Name
		replacement.Query = "select replacement"
		Expect(store.Update(ctx, source.Name, replacement, profilestore.UpdateOptions{ReplaceExisting: true})).To(Succeed())

		profiles, err := store.List(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(names(profiles)).To(ConsistOf("Dependent", "Target"))
		Expect(store.Get(ctx, target.Name)).To(Equal(replacement))
		updatedDependent, err := store.Get(ctx, dependent.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(updatedDependent.Imports).To(Equal([]string{"Target"}))
	})

	It("treats a canonical route slug collision as a name conflict", func() {
		source := sampleProfile("Source")
		target := sampleProfile("Existing Profile")
		Expect(store.Save(ctx, source)).To(Succeed())
		Expect(store.Save(ctx, target)).To(Succeed())

		renamed := source
		renamed.Name = "existing.profile"
		Expect(store.Update(ctx, source.Name, renamed, profilestore.UpdateOptions{})).To(
			MatchError(ContainSubstring(ProfileNameConflictCode)),
		)
	})

	// A file dropped into the directory by hand is named by its author, so the
	// store finds a profile by the name inside the file.
	Describe("a file not named by its slug", func() {
		var path string

		BeforeEach(func() {
			path = filepath.Join(store.Dir, "jms.incoming.yaml")
			Expect(store.Save(ctx, sampleProfile("jms.incoming"))).To(Succeed())
			Expect(os.Rename(filepath.Join(store.Dir, "jms-incoming.yaml"), path)).To(Succeed())
		})

		It("is saved and updated in place", func() {
			saved := sampleProfile("jms.incoming")
			saved.Query = "select saved"
			Expect(store.Save(ctx, saved)).To(Succeed())
			Expect(store.List(ctx)).To(Equal([]query.Profile{saved}))

			updated := saved
			updated.Query = "select updated"
			Expect(store.Update(ctx, saved.Name, updated, profilestore.UpdateOptions{})).To(Succeed())
			Expect(store.List(ctx)).To(Equal([]query.Profile{updated}))
			Expect(path).To(BeAnExistingFile())
		})

		It("is removed by a rename and by a delete", func() {
			renamed := sampleProfile("jms.received")
			Expect(store.Update(ctx, "jms.incoming", renamed, profilestore.UpdateOptions{})).To(Succeed())
			Expect(store.List(ctx)).To(Equal([]query.Profile{renamed}))
			Expect(path).NotTo(BeAnExistingFile())

			Expect(os.Rename(filepath.Join(store.Dir, "jms-received.yaml"), path)).To(Succeed())
			Expect(store.Delete(ctx, "jms.received")).To(Succeed())
			Expect(store.List(ctx)).To(BeEmpty())
		})
	})

	It("keeps an importer's queryFile when the profile it imports is renamed", func() {
		source := sampleProfile("Source")
		Expect(store.Save(ctx, source)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(store.Dir, "long.sql"), []byte("select long"), 0o600)).To(Succeed())
		dependent := sampleProfile("Dependent")
		dependent.Imports, dependent.Query, dependent.QueryFile = []string{"Source"}, "", "long.sql"
		dependent, err := dependent.ResolveQueryFile(store.Dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Save(ctx, dependent)).To(Succeed())

		renamed := source
		renamed.Name = "Renamed"
		Expect(store.Update(ctx, "Source", renamed, profilestore.UpdateOptions{})).To(Succeed())

		dependent.Imports = []string{"Renamed"}
		Expect(store.Get(ctx, "Dependent")).To(Equal(dependent))
	})

	It("passes explicit replacement through the update service without persisting it", func() {
		source := sampleProfile("Source")
		target := sampleProfile("Target")
		Expect(store.Save(ctx, source)).To(Succeed())
		Expect(store.Save(ctx, target)).To(Succeed())
		service, err := New(Options{
			Store:      func() (profilestore.Store, error) { return store, nil },
			Context:    func() dbcontext.Context { return dbcontext.New() },
			DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
		})
		Expect(err).NotTo(HaveOccurred())
		replacement := source
		replacement.Name = target.Name
		body := profileBody(replacement)
		body["replaceExisting"] = true

		updated, err := service.Save(ctx, body, source.Name)

		Expect(err).NotTo(HaveOccurred())
		Expect(updated).To(Equal(replacement))
		profiles, err := store.List(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(names(profiles)).To(Equal([]string{"Target"}))
		data, err := os.ReadFile(filepath.Join(store.Dir, "target.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("replaceExisting"))
	})

	// A create is a "Save as new": over a name already in use it would silently
	// overwrite that profile, so it is refused the way a conflicting rename is.
	It("refuses to create a profile whose name or slug an existing profile holds, leaving it unchanged", func() {
		existing := sampleProfile("Live Sales")
		Expect(store.Save(ctx, existing)).To(Succeed())
		service, err := New(Options{
			Store:      func() (profilestore.Store, error) { return store, nil },
			Context:    func() dbcontext.Context { return dbcontext.New() },
			DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
		})
		Expect(err).NotTo(HaveOccurred())

		var refused []error
		for _, name := range []string{"Live Sales", "live sales"} {
			duplicate := sampleProfile(name)
			duplicate.Query = "select duplicate"
			_, err := service.Save(ctx, profileBody(duplicate), "")
			refused = append(refused, err)
		}
		created := sampleProfile("Live Sales Copy")
		_, createErr := service.Save(ctx, profileBody(created), "")

		Expect(refused).To(HaveEach(MatchError(ContainSubstring(`conflicts with existing profile "Live Sales"`))))
		Expect(createErr).NotTo(HaveOccurred())
		Expect(store.Get(ctx, existing.Name)).To(Equal(existing))
		Expect(store.Get(ctx, created.Name)).To(Equal(created))
	})
})

func profileBody(profile query.Profile) map[string]any {
	data, err := json.Marshal(profile)
	Expect(err).NotTo(HaveOccurred())
	var body map[string]any
	Expect(json.Unmarshal(data, &body)).To(Succeed())
	return body
}
