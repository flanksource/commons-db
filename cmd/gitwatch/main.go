package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/flanksource/clicky"
	"github.com/flanksource/commons/xdg"
	"github.com/spf13/cobra"

	"github.com/flanksource/commons-db/cmd/gitwatch/internal/watch"
	"github.com/flanksource/commons-db/cmd/gitwatch/www"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := root().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	port int
	dir  string
	dev  bool
}

func root() *cobra.Command {
	var o options
	cmd := &cobra.Command{Use: "gitwatch", Short: "Watch everything that happens in a GitHub organization", SilenceErrors: true, SilenceUsage: true, Args: cobra.NoArgs,
		Long: "Shows an organization's pushes, pull requests, checks and repositories as they happen.\n\nOpen the page it prints: it shows the gh command that forwards the organization's events to it.",
		RunE: func(cmd *cobra.Command, _ []string) error { return o.serve(cmd.Context()) }}
	cmd.Flags().IntVarP(&o.port, "port", "p", 8080, "Port on this computer (0 for any free one)")
	cmd.Flags().StringVar(&o.dir, "dir", "", "Where to keep the events and the webhook's secret (default: $XDG_DATA_HOME/gitwatch, or ~/.local/share/gitwatch)")
	cmd.Flags().BoolVar(&o.dev, "dev", false, "Take the page from Vite on 127.0.0.1:5174")
	clicky.SetColoredHelp(cmd, clicky.DefaultHelpTheme())
	return cmd
}

func (o options) serve(ctx context.Context) error {
	if o.dir == "" {
		dir, err := xdg.DataDir("gitwatch")
		if err != nil {
			return err
		}
		o.dir = dir
	}
	ui, err := www.Handler(o.dev)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", o.port))
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	w, err := watch.Open(ctx, watch.Options{Dir: o.dir})
	if err != nil {
		return err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	handler, err := w.Handler(port, ui)
	if err != nil {
		return errors.Join(err, w.Close())
	}
	running, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.Run(running) }()
	server := http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return running }}
	shutdown := context.AfterFunc(running, func() {
		// Streams end with their context; a webhook may still be being stored.
		ending, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ending)
	})
	defer shutdown()
	fmt.Fprintf(os.Stderr, "gitwatch: open http://localhost:%d\n", port)
	err = server.Serve(listener)
	stop()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, w.Close())
}
