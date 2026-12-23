package fulltext

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"

	"github.com/flanksource/commons-db/search"
)

// contentVersion names what is written into the tables of schema. Bump it when that changes and schema does not, such
// as when prose or textindex.SplitName reads a text differently: a file of another version is not loaded.
const contentVersion = "2"

var indexVersion = crc32.ChecksumIEEE([]byte(schema + contentVersion))

// saveDelay is how long after a change the index is saved, so that several changes are written once.
var saveDelay = 30 * time.Second

// maxSaveDelay bounds the wait before a failed save is tried again, which doubles each time.
const maxSaveDelay = 10 * time.Minute

// saveAnyway is how old a file may get while nothing changes: it also says when the records were last read.
const saveAnyway = 24 * time.Hour

// saver writes the index, which is searched in memory, to a file the next process starts from.
type saver struct {
	wake    chan struct{}
	stop    context.CancelFunc
	done    sync.WaitGroup
	changed atomic.Bool
	saved   atomic.Int64 // when, in Unix seconds
}

func (i *Index) startSaving() {
	if i.options.IndexPath == "" {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	i.saver.wake, i.saver.stop = make(chan struct{}, 1), stop
	i.saver.done.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-i.saver.wake:
			}
			for delay := saveDelay; ; delay = min(2*delay, maxSaveDelay) {
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
				err := i.save(ctx)
				if err == nil {
					break
				}
				if ctx.Err() != nil {
					return
				}
				i.report(err)
			}
		}
	})
}

// saveSoon saves the index after a change to it, or when its file is old.
func (i *Index) saveSoon(changed bool) {
	if i.saver.stop == nil || !changed && time.Since(time.Unix(i.saver.saved.Load(), 0)) < saveAnyway {
		return
	}
	i.saver.changed.Store(true)
	select {
	case i.saver.wake <- struct{}{}:
	default:
	}
}

func (i *Index) stopSaving() error {
	if i.saver.stop == nil {
		return nil
	}
	i.saver.stop()
	i.saver.done.Wait()
	return i.save(context.Background())
}

func (i *Index) report(err error) {
	if i.options.OnError != nil {
		i.options.OnError(err)
	}
}

// save writes the index beside its file and then replaces it, so that a process never loads half of one. Processes
// sharing the file each replace it whole.
func (i *Index) save(ctx context.Context) (err error) {
	if !i.saver.changed.Swap(false) {
		return nil
	}
	path := i.options.IndexPath
	defer func() {
		if err != nil {
			i.saver.changed.Store(true)
			err = fmt.Errorf("save the full-text index to %s: %w", path, err)
		}
	}()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp") // readable by its owner only
	if err != nil {
		return err
	}
	if err := errors.Join(file.Close(), copyDatabase(ctx, i.db, file.Name(), sqliteConn.NewBackup)); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	i.saver.saved.Store(time.Now().Unix())
	return nil
}

type sqliteConn interface {
	NewBackup(path string) (*sqlite.Backup, error)
	NewRestore(path string) (*sqlite.Backup, error)
}

// copyDatabase copies db to or from the database at path, as begin says.
func copyDatabase(ctx context.Context, db *sql.DB, path string, begin func(sqliteConn, string) (*sqlite.Backup, error)) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	err = conn.Raw(func(raw any) error {
		held, ok := raw.(sqliteConn)
		if !ok {
			return fmt.Errorf("a connection of type %T cannot copy its database", raw)
		}
		backup, err := begin(held, (&url.URL{Scheme: "file", Path: path}).String())
		if err != nil {
			return err
		}
		_, err = backup.Step(-1)
		return errors.Join(err, backup.Finish())
	})
	return errors.Join(err, conn.Close())
}

// savedIndex reports whether path holds an index this version of the package can load.
func savedIndex(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	header := make([]byte, 100) // https://www.sqlite.org/fileformat.html#the_database_header
	_, err = io.ReadFull(file, header)
	if err := errors.Join(err, file.Close()); err != nil {
		return false, err
	}
	if !bytes.HasPrefix(header, []byte("SQLite format 3\x00")) {
		return false, errors.New("not an SQLite database")
	}
	return binary.BigEndian.Uint32(header[60:]) == indexVersion, nil
}

// openSaved loads the index saved at IndexPath into memory; nil when there is none of this version.
func (i *Index) openSaved(ctx context.Context) (*sql.DB, error) {
	path := i.options.IndexPath
	ok, err := savedIndex(path)
	if !ok || err != nil {
		return nil, err
	}
	file, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	db, err := memoryDatabase()
	if err != nil {
		return nil, err
	}
	if err := loadSaved(ctx, db, path); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	i.saver.saved.Store(file.ModTime().Unix())
	return db, nil
}

func loadSaved(ctx context.Context, db *sql.DB, path string) error {
	if err := copyDatabase(ctx, db, path, sqliteConn.NewRestore); err != nil {
		return err
	}
	// The file may have been replaced since its header was read.
	var version int32
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != int32(indexVersion) {
		return errors.New("it holds an index of another version")
	}
	var damage string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&damage); err != nil {
		return err
	}
	if damage != "ok" {
		return errors.New(damage)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := forgetUnread(ctx, tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// forgetUnread removes the docs last read longer than unusedDays ago, such as those of a scope that is gone.
func forgetUnread(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT scope, kind FROM reads WHERE at < ?", time.Now().AddDate(0, 0, -unusedDays).Unix())
	if err != nil {
		return err
	}
	type read struct {
		scope string
		kind  search.Kind
	}
	var unread []read
	for rows.Next() {
		var r read
		if err := rows.Scan(&r.scope, &r.kind); err != nil {
			return errors.Join(err, rows.Close())
		}
		unread = append(unread, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, r := range unread {
		if _, err := syncDocs(ctx, tx, r.scope, r.kind, nil); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM reads WHERE scope = ? AND kind = ?", r.scope, r.kind); err != nil {
			return err
		}
	}
	return nil
}
