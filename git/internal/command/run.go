package command

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"

	"github.com/flanksource/clicky/exec/observe"
)

type Options struct {
	Directory   string
	Args        []string
	Environment []string
	Input       []byte
	// Stdout, when set, receives git's output as it is written, and Result.Output is empty: for
	// output too large to hold, such as a bundle.
	Stdout io.Writer
	Stderr io.Writer
}

type Result struct {
	Output []byte
	Stderr string
	State  *os.ProcessState
}

func Run(ctx context.Context, options Options) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	finish := StartTiming(ctx, "commands")
	cmd := exec.CommandContext(ctx, "git", options.Args...)
	StopOnCancel(cmd)
	cmd.Dir, cmd.Env = options.Directory, options.Environment
	if cmd.Env == nil {
		cmd.Env = Environment()
	}
	if options.Input != nil {
		cmd.Stdin = bytes.NewReader(options.Input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if options.Stdout != nil {
		cmd.Stdout = options.Stdout
	}
	if options.Stderr != nil {
		cmd.Stderr = options.Stderr
	}
	reported := observe.Cmd(cmd)
	err := errors.Join(cmd.Run(), ctx.Err())
	reported.Exited(err, stderr.String())
	finish(err, subcommand(options.Args), cmd.ProcessState)
	return Result{Output: stdout.Bytes(), Stderr: stderr.String(), State: cmd.ProcessState}, err
}
