package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"time"

	"github.com/flanksource/clicky/exec/observe"
	"github.com/google/uuid"
)

type objectStream struct {
	ctx          context.Context
	cmd          *exec.Cmd
	reported     observe.Command
	input        io.WriteCloser
	output       *bufio.Reader
	stderr       bytes.Buffer
	finish       func(error, string, *os.ProcessState)
	closed       bool
	progress     ReadProgress
	observer     ReadObserver
	started      time.Time
	lastProgress time.Time
}

func openObjectStream(ctx context.Context, options command) (stream *objectStream, err error) {
	finish := startGitTiming(ctx, "commands")
	defer func() {
		if err != nil {
			finish(err, "cat-file", nil)
		}
	}()
	if err := requireGitFeature(ctx, gitCatFileBatchCommand); err != nil {
		return nil, err
	}
	stream = &objectStream{ctx: ctx, finish: finish, cmd: exec.CommandContext(ctx, "git", "cat-file", "--batch-command", "-Z")}
	stream.observer, _ = ctx.Value(readObserverKey{}).(ReadObserver)
	identity, ok := ctx.Value(readIdentityKey{}).(readIdentity)
	if !ok {
		identity.repository = options.dir
	}
	stream.progress = ReadProgress{ID: uuid.NewString(), Repository: identity.repository, Ref: identity.ref}
	stream.cmd.Dir, stream.cmd.Env = options.dir, options.env
	if stream.cmd.Env == nil {
		stream.cmd.Env = baseEnv()
	}
	stream.cmd.Stderr = &stream.stderr
	stream.input, err = stream.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := stream.cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Join(err, stream.input.Close())
	}
	stream.output = bufio.NewReader(output)
	stream.reported = observe.Cmd(stream.cmd)
	if err := stream.cmd.Start(); err != nil {
		stream.reported.Exited(err, "")
		return nil, errors.Join(err, stream.input.Close(), output.Close())
	}
	return stream, nil
}

func (stream *objectStream) read(object string, read func(batchBlob, io.Reader) error) error {
	if stream.started.IsZero() {
		stream.started = time.Now()
		stream.reportProgress()
	}
	if err := stream.request("contents", object); err != nil {
		return err
	}
	if err := readBatchObject(stream.output, object, func(blob batchBlob, reader io.Reader) error {
		return read(blob, progressReader{Reader: reader, stream: stream})
	}); err != nil {
		return stream.stop(err)
	}
	stream.progress.Current++
	stream.reportProgress()
	return nil
}

// info reads an object's header (its size) without its content.
func (stream *objectStream) info(object string) (batchBlob, error) {
	if err := stream.request("info", object); err != nil {
		return batchBlob{}, err
	}
	blob, err := readBatchHeader(stream.output, object)
	if err != nil {
		return batchBlob{}, stream.stop(err)
	}
	return blob, nil
}

func (stream *objectStream) request(verb, object string) error {
	if stream.closed {
		return fs.ErrClosed
	}
	if err := stream.ctx.Err(); err != nil {
		return stream.stop(err)
	}
	if _, err := io.WriteString(stream.input, verb+" "+object+"\x00"); err != nil {
		return stream.stop(err)
	}
	return nil
}

func (stream *objectStream) close() error { return stream.stop(nil) }

func (stream *objectStream) stop(cause error) error {
	if stream.closed {
		return nil
	}
	stream.closed = true
	if cause != nil {
		if err := stream.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			cause = errors.Join(cause, err)
		}
	}
	err := errors.Join(cause, stream.input.Close())
	if waitErr := stream.cmd.Wait(); waitErr != nil {
		exit, terminated := errors.AsType[*exec.ExitError](waitErr)
		requestErr := stream.ctx.Err()
		cancelledWorker := cause == nil && requestErr != nil && (errors.Is(waitErr, requestErr) || terminated && exit.ExitCode() == -1)
		if !cancelledWorker {
			err = errors.Join(err, fmt.Errorf("git cat-file --batch-command: %w: %s", waitErr, Redact(stream.stderr.String())))
		}
	}
	if cause != nil {
		err = errors.Join(err, stream.ctx.Err())
	}
	stream.reported.Exited(err, stream.stderr.String())
	stream.finish(err, "cat-file", stream.cmd.ProcessState)
	if !stream.started.IsZero() {
		stream.progress.Done, stream.progress.Err = true, errors.Join(err, stream.ctx.Err())
		stream.reportProgress()
	}
	return err
}

type progressReader struct {
	io.Reader
	stream *objectStream
}

func (r progressReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	r.stream.progress.Bytes += int64(n)
	if time.Since(r.stream.lastProgress) >= 100*time.Millisecond {
		r.stream.reportProgress()
	}
	return n, err
}

func (stream *objectStream) reportProgress() {
	if stream.observer == nil {
		return
	}
	stream.lastProgress = time.Now()
	stream.progress.BytesPerSecond = float64(stream.progress.Bytes) / time.Since(stream.started).Seconds()
	stream.observer(stream.ctx, stream.progress)
}
