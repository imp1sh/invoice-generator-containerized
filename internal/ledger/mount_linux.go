//go:build linux

package ledger

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// checkMount inspects the mount that holds dir. On NFS the ledger needs
// server-side locking: a mount with local locking makes the run lock
// node-local, so two nodes could issue at the same time. A soft mount is
// reported as a warning: per nfs(5), a soft timeout can silently corrupt
// writes.
func checkMount(dir string) (warning string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", nil
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", nil // no mount table: nothing to check
	}
	m, ok := mountFor(parseMountinfo(string(data)), abs)
	if !ok {
		return "", nil
	}
	return evaluateMount(m)
}

type mountInfo struct {
	mountPoint string
	fsType     string
	options    []string
}

// parseMountinfo reads the fields the check needs from
// /proc/self/mountinfo: the mount point, the file system type and the
// per-mount plus superblock options.
func parseMountinfo(data string) []mountInfo {
	var mounts []mountInfo
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		sep := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if len(fields) < 6 || sep < 0 || sep+1 >= len(fields) {
			continue
		}
		opts := strings.Split(fields[5], ",")
		if sep+3 < len(fields) {
			opts = append(opts, strings.Split(fields[sep+3], ",")...)
		}
		mounts = append(mounts, mountInfo{
			mountPoint: unescapeMount(fields[4]),
			fsType:     fields[sep+1],
			options:    opts,
		})
	}
	return mounts
}

// mountFor picks the mount with the longest mount point containing path;
// the last one wins on equal mount points (it is mounted on top).
func mountFor(mounts []mountInfo, path string) (mountInfo, bool) {
	best, found := mountInfo{}, false
	for _, m := range mounts {
		mp := m.mountPoint
		if mp != "/" && path != mp && !strings.HasPrefix(path, mp+"/") {
			continue
		}
		if !found || len(mp) >= len(best.mountPoint) {
			best, found = m, true
		}
	}
	return best, found
}

func evaluateMount(m mountInfo) (warning string, err error) {
	if !strings.HasPrefix(m.fsType, "nfs") {
		return "", nil
	}
	for _, o := range m.options {
		switch o {
		case "local_lock=all", "local_lock=posix":
			return "", fmt.Errorf("the ledger at %s is on an NFS mount with %s: the run lock would only be local — mount it with local_lock=none", m.mountPoint, o)
		case "nolock":
			return "", fmt.Errorf("the ledger at %s is on an NFS mount with nolock: the run lock would only be local — remove nolock", m.mountPoint)
		case "soft", "softerr":
			warning = fmt.Sprintf("the ledger at %s is on a %s NFS mount: a timeout can silently lose writes (nfs(5)) — mount it hard", m.mountPoint, o)
		}
	}
	return warning, nil
}

// unescapeMount decodes the octal escapes (\040 for a space) mountinfo
// uses in paths.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
