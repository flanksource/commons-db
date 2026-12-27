package www

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons-db/curl"
	"github.com/flanksource/commons-db/curl/document"
)

type Config struct {
	File      string
	Port      int
	Dev       bool
	Variables map[string]string
}

func Serve(ctx context.Context, c *curl.Client, cfg Config) error {
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		return err
	}
	defer listener.Close()
	address := listener.Addr().String()
	app, err := handler(ctx, c, cfg, address, rand.Text())
	if err != nil {
		return err
	}
	srv := http.Server{Handler: app, ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	fmt.Fprintf(os.Stderr, "fcurl listening on http://%s\n", address)
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func ui(dev bool) (http.Handler, error) {
	if dev {
		return httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "127.0.0.1:5173"}), nil
	}
	if _, err := assets.ReadFile("assets/dist/index.html"); err != nil {
		return nil, fmt.Errorf("missing web bundle, run make build: %w", err)
	}
	dist, err := fs.Sub(assets, "assets/dist")
	if err != nil {
		return nil, err
	}
	return http.FileServerFS(dist), nil
}

func handler(ctx context.Context, c *curl.Client, cfg Config, host, token string) (http.Handler, error) {
	web, err := ui(cfg.Dev)
	if err != nil {
		return nil, err
	}
	caps, err := c.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if !c.AllowsLocalFiles() {
		caps.Protocols = slices.DeleteFunc(caps.Protocols, func(p curl.Protocol) bool { return p == curl.ProtocolFILE })
	}
	var initial document.Source
	if cfg.File != "" {
		data, err := os.ReadFile(cfg.File)
		if err != nil {
			return nil, err
		}
		initial = document.Source{File: filepath.Base(cfg.File), Text: string(data)}
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", web)
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]any{"token": token, "initial": initial, "capabilities": caps})
	})
	mux.HandleFunc("GET /api/schema/{protocol}", func(w http.ResponseWriter, r *http.Request) {
		s, err := c.Schema(r.Context(), curl.Protocol(r.PathValue("protocol")))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		respond(w, document.Schema(s))
	})
	mux.HandleFunc("POST /api/{action}", func(w http.ResponseWriter, r *http.Request) {
		execute(w, r, c, cfg.Variables)
	})
	mux.HandleFunc("GET /sample/{name}", sample)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		origin := r.Header.Get("Origin")
		api := strings.HasPrefix(r.URL.Path, "/api/")
		if r.Host != host || origin != "" && origin != "http://"+host || api && r.Header.Get("Sec-Fetch-Site") == "cross-site" ||
			api && r.URL.Path != "/api/session" && r.Header.Get("X-Fcurl-Token") != token ||
			r.Method == "POST" && origin == "" {
			http.Error(w, "forbidden", 403)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func execute(w http.ResponseWriter, r *http.Request, c *curl.Client, defaults map[string]string) {
	var in struct {
		document.Input
		Continue bool `json:"continueOnError"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		http.Error(w, "expected one JSON object", 400)
		return
	}
	vars := map[string]string{}
	maps.Copy(vars, defaults)
	maps.Copy(vars, in.Variables)
	in.Variables = vars
	entries, err := document.Prepare(r.Context(), c, in.Input)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	switch r.PathValue("action") {
	case "validate":
		respond(w, entries)
	case "preview":
		previews := make([]map[string]any, len(entries))
		for i, q := range entries {
			previews[i] = preview(q, vars)
		}
		respond(w, previews)
	case "run":
		stream(w, r, c, document.Batch{Entries: entries, ContinueOnError: in.Continue})
	default:
		http.NotFound(w, r)
	}
}

func stream(w http.ResponseWriter, r *http.Request, c *curl.Client, b document.Batch) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event string, v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	}
	b.Start = func(p document.Position) error { return send("start", p) }
	b.Emit = func(result document.Result) error { return send("result", result) }
	err := document.Run(r.Context(), c, b)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		_ = send("error", err.Error())
		return
	}
	_ = send("done", true)
}

func preview(q document.Query, vars map[string]string) map[string]any {
	req := q.Request
	headers := make(map[string]string)
	for k := range req.Headers {
		headers[k] = "••••"
	}
	target, _, _ := strings.Cut(req.URL, "?")
	redact := func(value string) string {
		for _, secret := range vars {
			if secret != "" {
				value = strings.ReplaceAll(value, secret, "••••")
			}
		}
		return value
	}
	result := map[string]any{"name": q.Name, "url": redact(target), "method": redact(req.Method), "headers": headers, "timeout": redact(req.Timeout)}
	if req.Body != "" {
		result["bodyBytes"] = len(req.Body)
	}
	return result
}

func respond(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, "failed to write response", 500)
	}
}

func sample(w http.ResponseWriter, r *http.Request) {
	switch r.PathValue("name") {
	case "projects":
		respond(w, []map[string]string{{"name": "Atlas", "status": "active"}, {"name": "Northwind", "status": "paused"}})
	case "slow":
		select {
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			respond(w, map[string]string{"state": "complete"})
		}
	default:
		http.NotFound(w, r)
	}
}
