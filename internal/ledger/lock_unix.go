//go:build unix

package ledger

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// tryLock takes an exclusive POSIX record lock on the whole file without
// waiting. On NFSv4 the server holds this lock: it is released when the
// process exits, or when the client's lease expires if its node dies.
// It reports false when another process holds the lock.
func tryLock(f *os.File) (bool, error) {
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
	err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES) {
		return false, nil
	}
	return false, err
}
