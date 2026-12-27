package main

import (
	"bytes"
	"context"
	"fmt"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCLI(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "fcurl") }

var _ = Describe("CLI", func() {
	It("loads several files, masks request headers and shows response headers", func() {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Result", "yes")
			fmt.Fprint(w, r.URL.Path)
		}))
		defer s.Close()
		dir := GinkgoT().TempDir()
		first, second, vars := filepath.Join(dir, "first.yaml"), filepath.Join(dir, "second.yaml"), filepath.Join(dir, "values.yaml")
		Expect(os.WriteFile(vars, []byte("base: "+s.URL), 0600)).To(Succeed())
		Expect(os.WriteFile(first, []byte("name: selected\nurl: '{{base}}/first'\nheaders:\n  Authorization: secret-value\n"), 0600)).To(Succeed())
		Expect(os.WriteFile(second, []byte("url: '{{base}}/last'"), 0600)).To(Succeed())
		GinkgoT().Setenv("base", "invalid")
		cmd := root()
		cmd.SetArgs([]string{"run", first, second, "--variables", vars, "--verbose"})
		var out bytes.Buffer
		cmd.SetOut(&out)
		Expect(cmd.ExecuteContext(context.Background())).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("Authorization: [redacted]"), ContainSubstring("X-Result: yes"), ContainSubstring("/first"), ContainSubstring("/last")))
		Expect(out.String()).NotTo(ContainSubstring("secret-value"))
	})
	It("refuses to overwrite a source document with its own output", func() {
		file := filepath.Join(GinkgoT().TempDir(), "request.yaml")
		input := []byte("url: http://127.0.0.1:1/")
		Expect(os.WriteFile(file, input, 0600)).To(Succeed())
		cmd := root()
		cmd.SetArgs([]string{file, "-o", file})
		Expect(cmd.ExecuteContext(context.Background())).To(MatchError(ContainSubstring("input file")))
		Expect(os.ReadFile(file)).To(Equal(input))
	})
	It("accepts shorthand stdin, overrides environment and returns raw bytes", func() {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.URL.Path) }))
		defer s.Close()
		GinkgoT().Setenv("base", "invalid")
		cmd := root()
		cmd.SetArgs([]string{"-", "--var", "base=" + s.URL, "--raw", "--index", "2"})
		cmd.SetIn(bytes.NewBufferString("url: invalid\n---\nurl: '{{base}}/selected'"))
		var out bytes.Buffer
		cmd.SetOut(&out)
		Expect(cmd.ExecuteContext(context.Background())).To(Succeed())
		Expect(out.String()).To(Equal("/selected"))
	})
})
