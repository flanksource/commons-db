package sqlite

import (
	"fmt"
	"os"

	"github.com/flanksource/commons-db/localowner"
	"golang.org/x/sys/unix"
)

func checkPeer(fd int) error {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return err
	}
	if int(cred.Uid) != os.Geteuid() {
		return fmt.Errorf("sqlite: unauthorized UID %d", cred.Uid)
	}
	return nil
}
func checkTmpfs(path string, size int64) error {
	stat, err := localowner.InspectMount(path)
	if err != nil {
		return err
	}
	if !stat.Tmpfs {
		return fmt.Errorf("sqlite: %s is not tmpfs", path)
	}
	if size < 0 || stat.Available < uint64(size) {
		return fmt.Errorf("sqlite: insufficient tmpfs space for %d bytes", size)
	}
	return nil
}
