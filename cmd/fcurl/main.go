package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/flanksource/clicky"
	"github.com/flanksource/commons-db/cmd/fcurl/www"
	"github.com/flanksource/commons-db/curl"
	"github.com/flanksource/commons-db/curl/document"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := root().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	client                        curl.Options
	input                         document.Input
	variables                     string
	overrides                     []string
	keepGoing, raw, json, verbose bool
	output                        string
}

func root() *cobra.Command {
	var o options
	cmd := &cobra.Command{Use: "fcurl [files...]", Short: "Run YAML request documents with curl", SilenceErrors: true, SilenceUsage: true, Args: cobra.ArbitraryArgs, RunE: o.run}
	flags := cmd.PersistentFlags()
	flags.StringVar(&o.client.Executable, "curl", "curl", "curl executable")
	flags.StringVar(&o.client.Timeout, "timeout", "30s", "Default timeout per transfer")
	flags.BoolVar(&o.client.AllowLocalFiles, "allow-local-files", false, "Allow local file access for trusted requests")
	flags.BoolVar(&o.client.AllowCredentialForwarding, "allow-credential-forwarding", false, "Permit trusted redirects to forward credentials")
	flags.StringVar(&o.variables, "variables", "", "YAML variable file")
	flags.StringArrayVar(&o.overrides, "var", nil, "Set a variable (name=value)")
	flags.BoolVar(&o.json, "json", false, "Print structured JSON")
	for _, child := range []*cobra.Command{cmd, {Use: "run [files...]", Short: "Run selected requests", RunE: o.run}, {Use: "validate [files...]", Short: "Validate without transferring data", RunE: o.run}} {
		f := child.Flags()
		f.IntVar(&o.input.Index, "index", 0, "Select one request by 1-based index")
		f.StringVar(&o.input.Name, "name", "", "Select a request by name")
		if child.Name() != "validate" {
			f.BoolVar(&o.keepGoing, "continue-on-error", false, "Continue after a transfer failure")
			f.BoolVar(&o.raw, "raw", false, "Write just the body of one request")
			f.BoolVarP(&o.verbose, "verbose", "v", false, "Show headers, timing and diagnostics")
			f.StringVarP(&o.output, "output", "o", "", "Write output to a file")
		}
		if child != cmd {
			cmd.AddCommand(child)
		}
	}
	cmd.AddCommand(&cobra.Command{Use: "schema protocol", Short: "Print a request schema", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		schema, err := curl.Schema(curl.Protocol(strings.ToLower(args[0])))
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), document.Schema(schema))
	}}, &cobra.Command{Use: "protocols", Short: "List installed curl protocols", Args: cobra.NoArgs, RunE: o.protocols}, o.serve())
	clicky.SetColoredHelp(cmd, clicky.DefaultHelpTheme())
	return cmd
}

func (o *options) protocols(cmd *cobra.Command, _ []string) error {
	c, err := curl.NewClient(o.client)
	if err != nil {
		return err
	}
	v, err := c.Capabilities(cmd.Context())
	if err != nil {
		return err
	}
	if o.json {
		return writeJSON(cmd.OutOrStdout(), v)
	}
	for _, p := range v.Protocols {
		cmd.Println(p)
	}
	return nil
}
func (o *options) serve() *cobra.Command {
	var cfg www.Config
	cmd := &cobra.Command{Use: "serve [file]", Short: "Start the local query workspace", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			cfg.File = args[0]
		}
		vars, err := o.values(false)
		if err != nil {
			return err
		}
		cfg.Variables = vars
		c, err := curl.NewClient(o.client)
		if err != nil {
			return err
		}
		return www.Serve(cmd.Context(), c, cfg)
	}}
	cmd.Flags().IntVarP(&cfg.Port, "port", "p", 8080, "Loopback port (0 for automatic)")
	cmd.Flags().BoolVar(&cfg.Dev, "dev", false, "Proxy UI to Vite on 127.0.0.1:5173")
	return cmd
}

func (o *options) values(environment bool) (map[string]string, error) {
	values := map[string]string{}
	if environment {
		for _, pair := range os.Environ() {
			k, v, _ := strings.Cut(pair, "=")
			values[k] = v
		}
	}
	if o.variables != "" {
		data, err := os.ReadFile(o.variables)
		if err != nil {
			return nil, err
		}
		var vars map[string]string
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		if err := dec.Decode(&vars); err != nil {
			return nil, fmt.Errorf("%s: %w", o.variables, err)
		}
		if dec.Decode(new(yaml.Node)) != io.EOF {
			return nil, fmt.Errorf("%s: expected one variable mapping", o.variables)
		}
		for k, v := range vars {
			values[k] = v
		}
	}
	for _, pair := range o.overrides {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || k == "" {
			return nil, errors.New("--var requires name=value")
		}
		values[k] = v
	}
	return values, nil
}

func (o *options) run(cmd *cobra.Command, files []string) error {
	if cmd.Flags().Changed("index") && o.input.Index <= 0 {
		return errors.New("--index starts at 1")
	}
	if o.raw && (o.json || o.verbose) {
		return errors.New("--raw conflicts with --json and --verbose")
	}
	if len(files) == 0 {
		files = []string{"-"}
	}
	for _, file := range files {
		var data []byte
		var err error
		if file == "-" {
			data, err = io.ReadAll(cmd.InOrStdin())
		} else {
			data, err = os.ReadFile(file)
		}
		if err != nil {
			return err
		}
		o.input.Sources = append(o.input.Sources, document.Source{File: file, Text: string(data)})
	}
	vars, err := o.values(true)
	if err != nil {
		return err
	}
	o.input.Variables = vars
	if o.verbose {
		v := true
		o.client.Diagnostics = &curl.DiagnosticsOptions{Verbose: &v}
	}
	c, err := curl.NewClient(o.client)
	if err != nil {
		return err
	}
	entries, err := document.Prepare(cmd.Context(), c, o.input)
	if err != nil {
		return err
	}
	if cmd.Name() == "validate" {
		if o.json {
			return writeJSON(cmd.OutOrStdout(), entries)
		}
		cmd.Printf("%d valid requests\n", len(entries))
		return nil
	}
	if o.raw && len(entries) != 1 {
		return errors.New("--raw requires one request")
	}
	out := cmd.OutOrStdout()
	if o.output != "" {
		f, err := os.OpenFile(o.output, os.O_WRONLY|os.O_CREATE, 0600)
		if err != nil {
			return err
		}
		if err := o.prepareOutput(f); err != nil {
			return errors.Join(err, f.Close())
		}
		return errors.Join(o.execute(cmd.Context(), c, entries, f), f.Close())
	}
	return o.execute(cmd.Context(), c, entries, out)
}

func (o *options) prepareOutput(f *os.File) error {
	dest, err := f.Stat()
	if err != nil {
		return err
	}
	if !dest.Mode().IsRegular() {
		return errors.New("output must be a regular file")
	}
	paths := []string{o.variables}
	for _, src := range o.input.Sources {
		paths = append(paths, src.File)
	}
	for _, path := range paths {
		if path == "" || path == "-" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if os.SameFile(dest, info) {
			return fmt.Errorf("cannot overwrite input file %s", path)
		}
	}
	return f.Truncate(0)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (o *options) execute(ctx context.Context, c *curl.Client, entries []document.Query, out io.Writer) error {
	var results []document.Result
	if o.raw {
		entries[0].Request.Output = out
	}
	requests := map[int]curl.Request{}
	for _, entry := range entries {
		requests[entry.Index] = entry.Request
	}
	err := document.Run(ctx, c, document.Batch{Entries: entries, ContinueOnError: o.keepGoing, Emit: func(r document.Result) error {
		if o.json {
			results = append(results, r)
			return nil
		}
		if o.raw {
			return nil
		}
		if _, err := fmt.Fprintf(out, "[%d] %s · %s · %d · %.1f ms · %d bytes\n", r.Index, r.Name, r.Protocol, r.StatusCode, r.TotalSeconds*1000, len(r.Body)); err != nil {
			return err
		}
		if o.verbose {
			req := requests[r.Index]
			for _, key := range slices.Sorted(maps.Keys(req.Headers)) {
				if _, err := fmt.Fprintf(out, "> %s: [redacted]\n", key); err != nil {
					return err
				}
			}
			if req.Transfer != nil {
				for _, header := range req.Transfer.Header {
					key, _, hasValue := strings.Cut(header, ":")
					if !hasValue {
						key = "Header"
					}
					if _, err := fmt.Fprintf(out, "> %s: [redacted]\n", key); err != nil {
						return err
					}
				}
			}
			if err := r.Headers.Write(out); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "DNS %.1f ms  Connect %.1f ms  TLS %.1f ms  First byte %.1f ms\n%s\n", r.DNSSeconds*1000, r.ConnectSeconds*1000, r.TLSSeconds*1000, r.FirstByteSeconds*1000, r.Diagnostics); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintln(out, string(r.Body))
		return err
	}})
	if o.json {
		return errors.Join(err, writeJSON(out, results))
	}
	return err
}
