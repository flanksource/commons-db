package sqlite

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func checkPeer(fd int) error {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return err
	}
	if int(cred.Uid) != os.Geteuid() {
		return fmt.Errorf("sqlite: unauthorized UID %d", cred.Uid)
	}
	return nil
}
func checkTmpfs(path string, size int64) error {
	return fmt.Errorf("sqlite: tmpfs spool unsupported on Darwin, use socket streaming")
}
