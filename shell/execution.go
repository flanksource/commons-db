package shell

import (
	"fmt"
	"io"
	"strings"
	"time"

	clickyexec "github.com/flanksource/clicky/exec"
	"github.com/flanksource/commons-db/context"
)

type outputTail struct {
	data  []byte
	limit int
}

func (t *outputTail) Write(chunk []byte) (int, error) {
	if len(chunk) >= t.limit {
		t.data = append(t.data[:0], chunk[len(chunk)-t.limit:]...)
		return len(chunk), nil
	}
	if excess := len(t.data) + len(chunk) - t.limit; excess > 0 {
		t.data = t.data[:copy(t.data, t.data[excess:])]
	}
	t.data = append(t.data, chunk...)
	return len(chunk), nil
}

func newCommandOutput(live io.Writer, sensitiveValues []string, limit int) (io.Writer, *outputTail) {
	if limit <= 0 {
		if live == nil {
			return nil, nil
		}
		return newRedactingWriter(live, sensitiveValues), nil
	}
	tail := &outputTail{limit: limit}
	var destination io.Writer = tail
	if live != nil {
		destination = io.MultiWriter(tail, live)
	}
	return newRedactingWriter(destination, sensitiveValues), tail
}

func (t *outputTail) capture(raw string, sensitiveValues []string) string {
	if t != nil {
		return strings.TrimSpace(string(t.data))
	}
	return strings.TrimSpace(redactText(raw, sensitiveValues))
}

func (c commandContext) display() (string, []string) {
	path := c.displayPath
	if path == "" {
		path = redactText(c.cmd.Path, c.sensitiveValues)
	}
	args := c.displayArgs
	if args == nil {
		args = c.cmd.Args
	}
	redacted := make([]string, len(args))
	for index, arg := range args {
		redacted[index] = redactText(arg, c.sensitiveValues)
	}
	return path, redacted
}

func runProcess(ctx context.Context, process *clickyexec.Process) (*clickyexec.ExecResult, error) {
	done := make(chan *clickyexec.Process, 1)
	go func() { done <- process.Run() }()

	select {
	case completed := <-done:
		result := completed.Result()
		if result.ExitCode < 0 {
			return result, fmt.Errorf("command execution failed")
		}
		return result, nil
	case <-ctx.Done():
		completed := killStartedProcess(process, done)
		return completed.Result(), ctx.Err()
	}
}

func killStartedProcess(process *clickyexec.Process, done <-chan *clickyexec.Process) *clickyexec.Process {
	for process.Pid() == 0 {
		select {
		case completed := <-done:
			return completed
		case <-time.After(time.Millisecond):
		}
	}
	_ = process.KillTree()
	return <-done
}

func successCode(code int, configured []int) bool {
	if len(configured) == 0 {
		return code == 0
	}
	for _, allowed := range configured {
		if code == allowed {
			return true
		}
	}
	return false
}

func environmentMap(env []string) map[string]string {
	values := make(map[string]string, len(env))
	for _, item := range env {
		key, value, ok := splitEnv(item)
		if ok {
			values[key] = value
		}
	}
	return values
}
