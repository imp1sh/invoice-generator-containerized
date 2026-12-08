package ledger

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// publish writes data as dir/name, exactly once. The data goes to a
// temp file first, which is synced and then hard-linked to the final
// name: link(2) fails when the name exists, so a record appears complete
// or not at all and is never overwritten — also on NFS, where the server
// performs the link atomically. The returned error wraps fs.ErrExist
// when the name is taken.
func publish(dir, name string, data []byte) error {
	final := filepath.Join(dir, name)
	f, err := os.CreateTemp(dir, ".tmp-"+name+".*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", final, err)
	}
	tmp := f.Name()
	// The temp name always goes; the link keeps the inode alive.
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing %s: %w", final, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing %s: %w", final, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", final, err)
	}
	if err := os.Link(tmp, final); err != nil {
		// A retransmitted NFS LINK whose first attempt succeeded reports
		// EEXIST although the record is ours: then the final name is the
		// temp file's inode.
		if !errors.Is(err, fs.ErrExist) || !sameFile(tmp, final) {
			return fmt.Errorf("writing %s: %w", final, err)
		}
	}
	return syncDir(dir)
}

func sameFile(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ia, ib)
}

// syncDir makes a new directory entry durable on local file systems.
// File systems that cannot sync a directory are not an error.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	closeErr := d.Close()
	if err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
		return fmt.Errorf("syncing %s: %w", dir, err)
	}
	return closeErr
}
