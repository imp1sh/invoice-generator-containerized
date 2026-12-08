//go:build !unix

package ledger

import (
	"errors"
	"os"
)

// tryLock is not available here: the ledger needs POSIX record locks.
func tryLock(*os.File) (bool, error) {
	return false, errors.New("the ledger needs POSIX file locks, which this platform does not provide")
}
