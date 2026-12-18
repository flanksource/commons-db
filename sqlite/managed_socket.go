//go:build darwin || linux

package sqlite

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type frame struct {
	Version, Operation, Error, Batch string
	Digest                           [32]byte
	Size                             int64
	Deadline                         time.Time
}

func writeFrame(w io.Writer, f frame) error {
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(body) > 16384 {
		return errors.New("sqlite: oversized header")
	}
	if err := binary.Write(w, binary.BigEndian, uint16(len(body))); err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}

func readFrame(r io.Reader) (f frame, err error) {
	var n uint16
	if err = binary.Read(r, binary.BigEndian, &n); err != nil {
		return f, err
	}
	if n > 16384 {
		return f, errors.New("sqlite: oversized header")
	}
	b := make([]byte, n)
	if _, err = io.ReadFull(r, b); err != nil {
		return f, err
	}
	if err = json.Unmarshal(b, &f); err != nil {
		return f, err
	}
	if f.Error != "" {
		return f, errors.New(f.Error)
	}
	return f, nil
}

func (m *Managed) version() string {
	return m.protocol
}

func retryStartup(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func verifyPeer(c *net.UnixConn) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var peerErr error
	if err = raw.Control(func(fd uintptr) { peerErr = checkPeer(int(fd)) }); err != nil {
		return err
	}
	return peerErr
}

func (m *Managed) dial(ctx context.Context) (*net.UnixConn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", m.socket)
	if err != nil {
		return nil, err
	}
	conn := c.(*net.UnixConn)
	if err = verifyPeer(conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return conn, nil
}

func (m *Managed) exchange(ctx context.Context, c *net.UnixConn, op string, data []byte) (out []byte, err error) {
	defer func() { _ = c.Close() }()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	deadline, _ := ctx.Deadline()
	if err := c.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	req := frame{Version: m.version(), Operation: op, Size: int64(len(data)), Digest: sha256.Sum256(data), Deadline: deadline}
	if err := writeFrame(c, req); err != nil {
		return nil, err
	}
	ready, err := readFrame(c)
	if err != nil {
		return nil, err
	}
	if ready.Version != req.Version {
		return nil, errors.New("sqlite: incompatible socket version")
	}
	if op == "" {
		return nil, nil
	}
	if ready.Batch != "" {
		if err = seal(m.opts.SpoolDir, ready.Batch, data); err != nil {
			return nil, err
		}
		_, err = c.Write([]byte{1})
	} else {
		_, err = c.Write(data)
	}
	if err != nil {
		return nil, err
	}
	response, err := readFrame(c)
	if err != nil {
		return nil, err
	}
	if response.Size < 0 {
		return nil, errors.New("sqlite: invalid response size")
	}
	out, err = io.ReadAll(io.LimitReader(c, response.Size))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) != response.Size {
		return nil, io.ErrUnexpectedEOF
	}
	return out, nil
}

func transientAccept(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EINTR) ||
		errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EPROTO)
}

func (m *Managed) accept(acceptUnix func() (*net.UnixConn, error)) {
	const initialDelay = 5 * time.Millisecond
	delay := initialDelay
	for {
		conn, err := acceptUnix()
		if err != nil {
			if !transientAccept(err) {
				m.stateMu.Lock()
				if m.serviceErrorLocked() == nil {
					m.serveErr = fmt.Errorf("sqlite: owner listener stopped: %w", err)
					go func() { _ = m.Close() }()
				}
				m.stateMu.Unlock()
				return
			}
			select {
			case <-m.stopping:
				return
			case <-time.After(delay):
				delay = min(2*delay, time.Second)
			}
			continue
		}
		delay = initialDelay
		select {
		case m.slots <- struct{}{}:
			m.active.Go(func() {
				defer func() { <-m.slots }()
				defer func() { _ = conn.Close() }()
				if err := m.serve(conn); err != nil {
					_ = writeFrame(conn, frame{Error: err.Error()})
				}
			})
		default:
			_ = conn.Close()
		}
	}
}

func (m *Managed) serve(c *net.UnixConn) error {
	if err := verifyPeer(c); err != nil {
		return err
	}
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	req, err := readFrame(c)
	if err != nil {
		return err
	}
	if req.Version != m.version() {
		return errors.New("sqlite: incompatible owner version")
	}
	if req.Operation == "" {
		return writeFrame(c, frame{Version: req.Version})
	}
	if m.opts.Handlers[req.Operation] == nil {
		return fmt.Errorf("sqlite: unknown operation %q", req.Operation)
	}
	if req.Size < 0 || req.Size > m.opts.MaxBytes {
		return errors.New("sqlite: request exceeds byte limit")
	}
	deadline := time.Now().Add(10 * time.Minute)
	if req.Deadline.Before(deadline) {
		deadline = req.Deadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if err = c.SetDeadline(deadline); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if !m.budget.TryAcquire(req.Size) {
		return errors.New("sqlite: request byte budget busy")
	}
	defer m.budget.Release(req.Size)
	data, err := m.receive(c, req)
	if err != nil {
		return err
	}
	if sha256.Sum256(data) != req.Digest {
		return errors.New("sqlite: corrupt publication payload")
	}
	go func() { var b [1]byte; _, _ = c.Read(b[:]); cancel() }()
	out, err := m.run(ctx, req.Operation, data)
	if err != nil {
		return err
	}
	if err = writeFrame(c, frame{Size: int64(len(out))}); err != nil {
		return err
	}
	_, err = c.Write(out)
	return err
}

const spoolPrefix = "publication-"

func openSealed(path string, size int64) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != size || int(stat.Uid) != os.Geteuid() || stat.Nlink != 1 {
		return nil, errors.Join(errors.New("sqlite: invalid sealed batch"), f.Close())
	}
	return f, nil
}

func prepareSpool(dir string) error {
	if err := checkTmpfs(filepath.Dir(dir), 0); err != nil {
		return err
	}
	return privateDir(dir)
}

func clearSpool(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), spoolPrefix) && entry.IsDir() {
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func seal(root, id string, data []byte) error {
	if root == "" || !filepath.IsLocal(id) || filepath.Base(id) != id || !strings.HasPrefix(id, spoolPrefix) {
		return errors.New("sqlite: invalid spool ID")
	}
	dir := filepath.Join(root, id)
	f, err := os.OpenFile(filepath.Join(dir, "partial"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "sealed"))
}

func (m *Managed) receive(c *net.UnixConn, req frame) (data []byte, err error) {
	ready := frame{Version: req.Version}
	var src io.Reader = c
	if root := m.opts.SpoolDir; root != "" && req.Size >= m.opts.SpoolThreshold {
		if err = checkTmpfs(root, req.Size); err != nil {
			return nil, err
		}
		dir, e := os.MkdirTemp(root, spoolPrefix)
		if e != nil {
			return nil, e
		}
		defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
		ready.Batch = filepath.Base(dir)
		if err = writeFrame(c, ready); err != nil {
			return nil, err
		}
		var b [1]byte
		if _, err = io.ReadFull(c, b[:]); err != nil {
			return nil, err
		}
		if b[0] != 1 {
			return nil, errors.New("sqlite: invalid seal")
		}
		f, e := openSealed(filepath.Join(dir, "sealed"), req.Size)
		if e != nil {
			return nil, e
		}
		defer func() { _ = f.Close() }()
		src = f
	} else if err = writeFrame(c, ready); err != nil {
		return nil, err
	}
	data = make([]byte, req.Size)
	_, err = io.ReadFull(src, data)
	return data, err
}
