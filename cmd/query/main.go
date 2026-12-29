package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/commons-db/cmd/query/internal/commands"
	"github.com/flanksource/commons-db/connection/awssdk"
	"github.com/flanksource/commons-db/connection/azuresdk"
	_ "github.com/flanksource/commons/logger/yamlcolor"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func main() {
	// query is an interactive CLI: keep AWS profiles/SSO/credential_process and
	// Azure CLI sign-in working, which the SDK-free built-in chains omit.
	awssdk.Install()
	azuresdk.Install()
	options := commands.Options{
		Args: os.Args[1:], Stdout: os.Stdout, Stderr: os.Stderr,
		BuildInfo: commands.BuildInfo{Version: version, Commit: commit, Date: date},
	}
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == commands.ProjectionStep {
		options.Stdout = os.Stderr // stdout carries the protocol
		if err := commands.ServeProjectionStep(context.Background(), options); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	root, err := commands.New(options)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
