// Package curl runs a single transfer using an installed curl executable.
package curl

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type Protocol string

const (
	GET          = "GET"
	POST         = "POST"
	PUT          = "PUT"
	DELETE       = "DELETE"
	PATCH        = "PATCH"
	HEAD         = "HEAD"
	FTPMultiCWD  = "multicwd"
	FTPNoCWD     = "nocwd"
	FTPSingleCWD = "singlecwd"
)

type Capabilities struct {
	Version   string     `json:"version"`
	Protocols []Protocol `json:"protocols"`
	Features  []string   `json:"features"`
	Flags     []string   `json:"flags"`
}
type Client struct {
	options Options
	mu      sync.Mutex
	caps    *Capabilities
}

func NewClient(opts Options) (*Client, error) {
	if opts.Executable == "" {
		opts.Executable = "curl"
	}
	path, err := exec.LookPath(opts.Executable)
	if err != nil {
		return nil, fmt.Errorf("locate curl: %w", err)
	}
	opts.Executable = path
	if opts.MaxBodyBytes < 0 {
		return nil, fmt.Errorf("negative MaxBodyBytes")
	}
	if opts.MaxBodyBytes == 0 {
		opts.MaxBodyBytes = 16 << 20
	}
	return &Client{options: opts}, nil
}

// AllowsLocalFiles reports whether this client accepts file URLs and local paths.
func (c *Client) AllowsLocalFiles() bool { return c.options.AllowLocalFiles }

func (c *Client) Capabilities(ctx context.Context) (Capabilities, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps == nil {
		version, err := exec.CommandContext(ctx, c.options.Executable, "-q", "--version").Output()
		if err != nil {
			return Capabilities{}, fmt.Errorf("curl --version: %w", err)
		}
		help, err := exec.CommandContext(ctx, c.options.Executable, "-q", "--help", "all").Output()
		if err != nil {
			return Capabilities{}, fmt.Errorf("curl --help all: %w", err)
		}
		caps, err := parseCapabilities(string(version), string(help))
		if err != nil {
			return Capabilities{}, err
		}
		c.caps = &caps
	}
	v := *c.caps
	v.Protocols = slices.Clone(v.Protocols)
	v.Features = slices.Clone(v.Features)
	v.Flags = slices.Clone(v.Flags)
	return v, nil
}

var flagPattern = regexp.MustCompile(`(?m)^\s*(?:-\S,\s*)?--([a-zA-Z0-9.-]+)`)

func parseCapabilities(version, help string) (Capabilities, error) {
	var v Capabilities
	for _, line := range strings.Split(version, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "curl":
			v.Version = fields[1]
			if strings.Contains(line, "c-ares/") {
				v.Features = append(v.Features, "c-ares")
			}
		case "Protocols:":
			for _, p := range fields[1:] {
				v.Protocols = append(v.Protocols, Protocol(p))
			}
		case "Features:":
			v.Features = append(v.Features, fields[1:]...)
		}
	}
	for _, m := range flagPattern.FindAllStringSubmatch(help, -1) {
		v.Flags = append(v.Flags, m[1])
	}
	var major, minor int
	if _, err := fmt.Sscanf(v.Version, "%d.%d", &major, &minor); err != nil || len(v.Protocols) == 0 || len(v.Flags) == 0 {
		return v, fmt.Errorf("invalid curl version or help output")
	}
	if major < 7 || major == 7 && minor < 72 {
		return v, fmt.Errorf("curl %s: need 7.72.0 or newer for JSON transfer statistics", v.Version)
	}
	return v, nil
}

func (v Capabilities) supports(o Option) bool {
	if !slices.Contains(v.Flags, o.Name) {
		return false
	}
	feature := strings.ReplaceAll(o.Requires, "/", "")
	if feature == "TLS" {
		feature = "SSL"
	}
	return feature == "" || slices.Contains(v.Features, feature)
}

// Validate checks a request against this installation without starting a transfer.
func (c *Client) Validate(ctx context.Context, r Request) error {
	v, err := c.Capabilities(ctx)
	if err != nil {
		return err
	}
	_, err = c.config(r, "", v)
	return err
}

func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	return c.execute(ctx, r, "")
}
