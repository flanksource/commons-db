package exec_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons/properties"

	"github.com/flanksource/commons-db/connection/store"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	execprovider "github.com/flanksource/commons-db/query/providers/exec"
	"github.com/flanksource/commons-db/types"
)

func TestExec(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Query Exec Provider Suite")
}

const (
	arrayOutput  = `[{"name":"dev","db":"a"},{"name":"qa","db":"b"}]`
	ndjsonOutput = "{\"name\":\"dev\"}\n{\"name\":\"qa\"}\n"
	nestedOutput = `{"data":{"contexts":[{"name":"dev"},{"name":"qa"}]}}`
	objectOutput = `{"name":"dev"}`
	secretEnv    = "COMMONS_DB_EXEC_TEST_PASSTHROUGH"
	envValue     = "twelve-chars"
)

func run(options map[string]any) ([]query.Row, error) {
	result, err := query.Execute(context.New(), query.Profile{
		Name:     "exec-test",
		Provider: query.ProviderConfig{Type: "exec", Options: options},
	})
	if err != nil {
		return nil, err
	}
	return result.Rows, nil
}

func printf(output string, extra map[string]any) map[string]any {
	options := map[string]any{"command": "printf", "args": []string{output}}
	for key, value := range extra {
		options[key] = value
	}
	return options
}

var _ = Describe("exec provider opt-in", func() {
	BeforeEach(func() {
		properties.Unset(execprovider.EnabledProperty)
		DeferCleanup(properties.Unset, execprovider.EnabledProperty)
	})

	It("refuses to run a command until the host opts in", func() {
		marker := filepath.Join(GinkgoT().TempDir(), "ran")
		_, err := run(map[string]any{"command": "touch", "args": []string{marker}})
		Expect(err).To(MatchError(ContainSubstring(execprovider.EnabledProperty)))
		Expect(marker).ToNot(BeAnExistingFile())
	})

	It("runs once Enable opts the host in", func() {
		execprovider.Enable()
		rows, err := run(printf(objectOutput, nil))
		Expect(err).ToNot(HaveOccurred())
		Expect(rows).To(HaveLen(1))
	})

	It("keeps an explicit opt-out over Enable", func() {
		properties.Set(execprovider.EnabledProperty, "false")
		execprovider.Enable()
		_, err := run(printf(objectOutput, nil))
		Expect(err).To(MatchError(ContainSubstring(execprovider.EnabledProperty)))
	})
})

var _ = Describe("exec provider", func() {
	BeforeEach(func() {
		properties.Set(execprovider.EnabledProperty, "true")
		DeferCleanup(properties.Unset, execprovider.EnabledProperty)
	})

	It("delivers NDJSON rows before the process exits and forwards stderr", func() {
		marker := filepath.Join(GinkgoT().TempDir(), "next")
		var stderr bytes.Buffer
		profile := query.Profile{Name: "exec-stream", Provider: query.ProviderConfig{Type: "exec", Options: map[string]any{
			"format": "ndjson", "command": "sh", "timeout": "5s",
			"args": []string{"-c", `printf '%s\n' '::progress::1/2' >&2
printf '%s\n' '{"name":"first"}'
while [ ! -f "$1" ]; do sleep 0.01; done
printf '%s\n' '{"name":"second"}'`, "exec-test", marker},
		}}}
		var rows []query.Row
		ctx := execprovider.WithStderr(context.New(), &stderr)
		for page, err := range query.ExecutePages(ctx, profile, query.PageRequest{Limit: 50, ReadAll: true}) {
			Expect(err).NotTo(HaveOccurred())
			rows = append(rows, page.Rows...)
			if len(rows) == 1 {
				Expect(os.WriteFile(marker, nil, 0o600)).To(Succeed())
			}
		}
		Expect(rows).To(Equal([]query.Row{{"name": "first"}, {"name": "second"}}))
		Expect(stderr.String()).To(ContainSubstring("::progress::1/2"))
	})

	It("redacts streamed diagnostics and refuses to deliver a row containing an environment value", func() {
		GinkgoT().Setenv(secretEnv, envValue)
		var stderr bytes.Buffer
		profile := query.Profile{Name: "exec-redaction", Provider: query.ProviderConfig{Type: "exec", Options: map[string]any{
			"format": "ndjson", "command": "sh", "passthroughEnv": []string{secretEnv},
			"args": []string{"-c", `printf '%s\n' "$COMMONS_DB_EXEC_TEST_PASSTHROUGH" >&2
printf '{"name":"%s"}\n' "$COMMONS_DB_EXEC_TEST_PASSTHROUGH"`},
		}}}
		ctx := execprovider.WithStderr(context.New(), &stderr)
		rows, err := query.CollectRows(query.Rows(query.ExecutePages(ctx, profile, query.PageRequest{Limit: 50, ReadAll: true})))
		Expect(err).To(MatchError(ContainSubstring("value redacted")))
		Expect(err.Error()).NotTo(ContainSubstring(envValue))
		Expect(rows).To(BeEmpty())
		Expect(stderr.String()).To(Equal("[REDACTED]\n"))
	})

	DescribeTable("marks an NDJSON row ceiling as truncated only when there are additional rows",
		func(output string, truncated bool) {
			profile := query.Profile{Name: "exec-stream", Provider: query.ProviderConfig{
				Type: "exec", Options: printf(output, map[string]any{"format": "ndjson"}),
			}}
			var rows []query.Row
			var gotTruncated bool
			for page, err := range query.ExecutePages(context.New(), profile, query.PageRequest{Limit: 1, Ceiling: 1, ReadAll: true}) {
				Expect(err).NotTo(HaveOccurred())
				rows = append(rows, page.Rows...)
				gotTruncated = gotTruncated || page.Truncated
			}
			Expect(rows).To(Equal([]query.Row{{"name": "dev"}}))
			Expect(gotTruncated).To(Equal(truncated))
		},
		Entry("at the ceiling", "{\"name\":\"dev\"}\n", false),
		Entry("above the ceiling", ndjsonOutput, true),
	)

	DescribeTable("parses stdout into rows",
		func(options map[string]any, names []string) {
			rows, err := run(options)
			Expect(err).ToNot(HaveOccurred())
			var got []any
			for _, row := range rows {
				got = append(got, row["name"])
			}
			Expect(got).To(HaveExactElements(toAny(names)...))
		},
		Entry("a json array is one row per object", printf(arrayOutput, nil), []string{"dev", "qa"}),
		Entry("a single json object is one row", printf(objectOutput, map[string]any{"format": "json"}), []string{"dev"}),
		Entry("ndjson is one row per line", printf(ndjsonOutput, map[string]any{"format": "ndjson"}), []string{"dev", "qa"}),
		Entry("auto reads ndjson", printf(ndjsonOutput, nil), []string{"dev", "qa"}),
		Entry("auto reads a single array", printf(arrayOutput, map[string]any{"format": "auto"}), []string{"dev", "qa"}),
		Entry("jsonpath selects a nested array", printf(nestedOutput, map[string]any{"jsonpath": "$.data.contexts"}), []string{"dev", "qa"}),
	)

	It("keeps every field of an object as a row key", func() {
		rows, err := run(printf(arrayOutput, nil))
		Expect(err).ToNot(HaveOccurred())
		Expect(rows).To(Equal([]query.Row{{"name": "dev", "db": "a"}, {"name": "qa", "db": "b"}}))
	})

	DescribeTable("fails loud",
		func(options map[string]any, message string) {
			_, err := run(options)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("a non-zero exit names the command and the exit code", map[string]any{"command": "false"}, `"false"`),
		Entry("a failing command's stderr is reported", map[string]any{"command": "ls", "args": []string{"/commons-db-no-such-path"}}, "commons-db-no-such-path"),
		Entry("a missing command", map[string]any{"command": "commons-db-no-such-command"}, "commons-db-no-such-command"),
		Entry("invalid json names the command", printf("not json", nil), `"printf"`),
		Entry("two values where json wants one", printf(ndjsonOutput, map[string]any{"format": "json"}), "exactly one"),
		Entry("an ndjson line that is an array", printf("[{\"name\":\"dev\"}]\n", map[string]any{"format": "ndjson"}), "ndjson"),
		Entry("a jsonpath that matches nothing", printf(objectOutput, map[string]any{"jsonpath": "$.missing"}), "matched no data"),
		Entry("a timeout shorter than the command", map[string]any{"command": "sleep", "args": []string{"5"}, "timeout": "100ms"}, "deadline exceeded"),
		Entry("a working directory that does not exist", printf(objectOutput, map[string]any{"dir": "/commons-db-no-such-dir"}), "commons-db-no-such-dir"),
		Entry("a missing command option", map[string]any{}, "command is required"),
	)

	Describe("environment", func() {
		AfterEach(func() { _ = os.Unsetenv(secretEnv) })

		It("does not hand the host environment to the command", func() {
			Expect(os.Setenv(secretEnv, envValue)).To(Succeed())
			rows, err := run(envLength(secretEnv, nil))
			Expect(err).ToNot(HaveOccurred())
			Expect(rows).To(Equal([]query.Row{{"length": float64(0)}}))
		})

		It("passes through only the named host variables", func() {
			Expect(os.Setenv(secretEnv, envValue)).To(Succeed())
			rows, err := run(envLength(secretEnv, map[string]any{"passthroughEnv": []string{secretEnv}}))
			Expect(err).ToNot(HaveOccurred())
			Expect(rows).To(Equal([]query.Row{{"length": float64(len(envValue))}}))
		})

		It("sets declared variables", func() {
			declared := map[string]any{"env": []map[string]any{{"name": "FROM_PROFILE", "value": envValue}}}
			rows, err := run(envLength("FROM_PROFILE", declared))
			Expect(err).ToNot(HaveOccurred())
			Expect(rows).To(Equal([]query.Row{{"length": float64(len(envValue))}}))
		})

		It("refuses stdout the shell runner redacted rather than returning corrupted rows", func() {
			declared := map[string]any{"command": "printenv", "args": []string{"FROM_PROFILE"}, "env": []map[string]any{{"name": "FROM_PROFILE", "value": objectOutput}}}
			_, err := run(declared)
			Expect(err).To(MatchError(ContainSubstring("redacted")))
		})
	})

	DescribeTable("Validate refuses what the provider would refuse",
		func(options execprovider.ExecOptions, message string) {
			Expect(options.Validate()).To(MatchError(ContainSubstring(message)))
		},
		Entry("no command", execprovider.ExecOptions{}, "command is required"),
		Entry("an unknown format", execprovider.ExecOptions{Command: "x", Format: "yaml"}, `unsupported exec format "yaml"`),
		Entry("a timeout that is no duration", execprovider.ExecOptions{Command: "x", Timeout: "soon"}, "invalid exec timeout"),
		Entry("a timeout that never waits", execprovider.ExecOptions{Command: "x", Timeout: "0s"}, "must be positive"),
	)

	It("accepts a command with the default format", func() {
		Expect(execprovider.ExecOptions{Command: "x", Env: []types.EnvVar{{Name: "A", ValueStatic: "b"}}}.Validate()).To(Succeed())
	})

	Describe("with a connection", func() {
		var dir string
		connections := func() string {
			dir = GinkgoT().TempDir()
			return dir
		}
		runWith := func(connection string, options map[string]any) ([]query.Row, error) {
			resolved, err := store.New(store.Layer{Name: store.LayerGlobal, Dir: dir})
			Expect(err).ToNot(HaveOccurred())
			ctx := context.New().WithConnectionResolver(resolved.ResolveConnection)
			result, err := query.Execute(ctx, query.Profile{
				Name:     "exec-connection-test",
				Provider: query.ProviderConfig{Type: "exec", Connection: connection, Options: options},
			})
			if err != nil {
				return nil, err
			}
			return result.Rows, nil
		}

		It("runs the command with an aws connection's credentials, not the host's", func() {
			store := connections()
			Expect(os.WriteFile(filepath.Join(store, "aws.yaml"), []byte(`apiVersion: mission-control.flanksource.com/v1
kind: Connection
metadata: {name: inventory, namespace: examples}
spec:
  aws:
    region: eu-west-1
    accessKey: {value: example-access}
    secretKey: {value: example-secret}
`), 0600)).To(Succeed())
			GinkgoT().Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent/host-credentials")

			rows, err := runWith("connection://examples/inventory", map[string]any{
				"command": "sh", "passthroughEnv": []string{"AWS_SHARED_CREDENTIALS_FILE"},
				"args": []string{"-c", `awk '/aws_access_key_id/{n++} END {printf "{\"keys\":%d,\"region\":\"%s\",\"host\":%s}", n, ENVIRON["AWS_DEFAULT_REGION"], (ENVIRON["AWS_SHARED_CREDENTIALS_FILE"] == "/nonexistent/host-credentials") ? "true" : "false"}' "$AWS_SHARED_CREDENTIALS_FILE"`},
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(rows).To(HaveLen(1))
			Expect(rows[0]).To(Equal(query.Row{"keys": float64(1), "region": "eu-west-1", "host": false}))
		})

		Describe("connectionEnv", func() {
			sqlServer := func() {
				Expect(os.WriteFile(filepath.Join(connections(), "sql.yaml"), []byte(`apiVersion: mission-control.flanksource.com/v1
kind: Connection
metadata: {name: monitor, namespace: examples}
spec:
  type: sql_server
  url: {value: "sqlserver://db.example.com?database=master"}
  username: {value: example-monitor}
  password: {value: example-monitor-secret}
`), 0600)).To(Succeed())
			}
			options := func() map[string]any {
				return map[string]any{
					"command":       "sh",
					"connectionEnv": map[string]any{"username": "DB_USER", "password": "DB_PASSWORD"},
					"args": []string{"-c", `u=false; p=false; test "$DB_USER" = example-monitor && u=true; test "$DB_PASSWORD" = example-monitor-secret && p=true; printf '{"user":%s,"secret":%s}' $u $p`},
				}
			}

			It("sets the connection's username and password in the variables it names", func() {
				sqlServer()
				rows, err := runWith("connection://examples/monitor", options())
				Expect(err).ToNot(HaveOccurred())
				Expect(rows).To(Equal([]query.Row{{"user": true, "secret": true}}))
			})

			It("runs with neither variable set when the request names no connection", func() {
				connections()
				rows, err := runWith("", options())
				Expect(err).ToNot(HaveOccurred())
				Expect(rows).To(Equal([]query.Row{{"user": false, "secret": false}}))
			})

			It("refuses a connection without the credential it names, before running anything", func() {
				Expect(os.WriteFile(filepath.Join(connections(), "sql.yaml"), []byte(`apiVersion: mission-control.flanksource.com/v1
kind: Connection
metadata: {name: monitor, namespace: examples}
spec:
  type: sql_server
  url: {value: "sqlserver://db.example.com?database=master"}
  username: {value: example-monitor}
`), 0600)).To(Succeed())
				marker := filepath.Join(GinkgoT().TempDir(), "ran")
				_, err := runWith("connection://examples/monitor", map[string]any{"command": "touch", "args": []string{marker},
					"connectionEnv": map[string]any{"username": "DB_USER", "password": "DB_PASSWORD"}})
				Expect(err).To(MatchError(And(ContainSubstring("password"), ContainSubstring("connection://examples/monitor"))))
				Expect(marker).ToNot(BeAnExistingFile())
			})
		})

		It("refuses a connection that is not aws, before running anything", func() {
			store := connections()
			Expect(os.WriteFile(filepath.Join(store, "http.yaml"), []byte(`apiVersion: mission-control.flanksource.com/v1
kind: Connection
metadata: {name: inventory, namespace: examples}
spec:
  http:
    url: http://localhost:1
`), 0600)).To(Succeed())
			marker := filepath.Join(GinkgoT().TempDir(), "ran")

			_, err := runWith("connection://examples/inventory", map[string]any{"command": "touch", "args": []string{marker}})

			Expect(err).To(MatchError(And(ContainSubstring("aws"), ContainSubstring("connection://examples/inventory"))))
			Expect(marker).ToNot(BeAnExistingFile())
		})
	})

	Describe("with variables of the host's", func() {
		runGiven := func(given execprovider.Environment, options map[string]any) ([]query.Row, error) {
			result, err := query.Execute(execprovider.WithEnvironment(context.New(), given), query.Profile{
				Name: "exec-environment-test", Provider: query.ProviderConfig{Type: "exec", Options: options}})
			if err != nil {
				return nil, err
			}
			return result.Rows, nil
		}
		printing := map[string]any{"command": "sh", "args": []string{"-c", `printf '{"site":"%s"}' "$SITE"`}}

		It("sets them, and lets the command print one that is no secret", func() {
			rows, err := runGiven(execprovider.Environment{Vars: map[string]string{"SITE": "qa-example"}}, printing)
			Expect(err).ToNot(HaveOccurred())
			Expect(rows).To(Equal([]query.Row{{"site": "qa-example"}}))
		})

		DescribeTable("refuses output holding a secret", func(value string) {
			_, err := runGiven(execprovider.Environment{Vars: map[string]string{"SITE": value}, Sensitive: []string{"hunter2-example"}}, printing)
			Expect(err).To(MatchError(And(ContainSubstring("redacted by the shell runner"), Not(ContainSubstring("hunter2")))))
		},
			Entry("that is the variable", "hunter2-example"),
			Entry("that is part of it", "db://ada:hunter2-example@db.example"),
		)

		DescribeTable("refuses output holding only the secret in a longer value", func(format string) {
			_, err := runGiven(execprovider.Environment{Vars: map[string]string{"SITE": "db://ada:hunter2-example@db.example"}, Sensitive: []string{"hunter2-example"}},
				map[string]any{"command": "sh", "format": format, "args": []string{"-c", `rest=${SITE#*ada:}; printf '{"site":"%s"}\n' "${rest%@*}"`}})
			Expect(err).To(MatchError(And(ContainSubstring("redacted by the shell runner"), Not(ContainSubstring("hunter2")))))
		}, Entry(nil, "json"), Entry(nil, "ndjson"))

		It("prefers them to the environment's, and the profile's to them", func() {
			GinkgoT().Setenv("SITE", "from-the-environment")
			rows, err := runGiven(execprovider.Environment{Vars: map[string]string{"SITE": "given", "OWN": "given"}}, map[string]any{
				"command": "sh", "passthroughEnv": []string{"SITE"}, "env": []map[string]any{{"name": "OWN", "value": "the-profile"}},
				"args": []string{"-c", `test "$SITE" = given && test "$OWN" = the-profile && printf '{"ok":true}'`}})
			Expect(err).ToNot(HaveOccurred())
			Expect(rows).To(Equal([]query.Row{{"ok": true}}))
		})
	})

	It("refuses invalid options before running anything", func() {
		_, err := run(map[string]any{"command": "touch", "args": []string{"commons-db-exec-must-not-exist"}, "format": "yaml"})
		Expect(err).To(MatchError(ContainSubstring("unsupported exec format")))
		Expect("commons-db-exec-must-not-exist").ToNot(BeAnExistingFile())
	})
})

// envLength prints the length of a variable as JSON, so a value is observed
// without appearing in stdout, where the shell runner would redact it.
func envLength(name string, extra map[string]any) map[string]any {
	program := `BEGIN { printf "{\"length\":%d}", length(ENVIRON["` + name + `"]) }`
	options := map[string]any{"command": "awk", "args": []string{program}}
	for key, value := range extra {
		options[key] = value
	}
	return options
}

func toAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}
