//go:build linux

package ledger

import (
	"strings"
	"testing"
)

const sampleMountinfo = `22 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p2 rw
610 22 0:56 / /data/out rw,noatime - nfs4 filer:/export/out rw,vers=4.2,rsize=1048576,wsize=1048576,namlen=255,soft,proto=tcp6,timeo=600,retrans=2,sec=sys,local_lock=none
611 22 0:57 / /data/locked rw,noatime - nfs4 filer:/export/locked rw,vers=4.2,hard,local_lock=all
612 22 0:58 / /data/hard rw,noatime - nfs4 filer:/export/hard rw,vers=4.2,hard,local_lock=none
613 22 0:59 / /data/with\040space rw - tmpfs tmpfs rw
`

func TestMountCheck(t *testing.T) {
	mounts := parseMountinfo(sampleMountinfo)
	cases := []struct {
		path      string
		mount     string
		wantErr   bool
		wantWarn  bool
		warnMatch string
	}{
		{"/data/out/lists", "/data/out", false, true, "soft"},
		{"/data/locked/lists", "/data/locked", true, false, ""},
		{"/data/hard/lists", "/data/hard", false, false, ""},
		{"/data/with space/lists", "/data/with space", false, false, ""},
		{"/data/outside", "/", false, false, ""},
		{"/data/outer/lists", "/", false, false, ""}, // /data/out must not match /data/outer
	}
	for _, c := range cases {
		m, ok := mountFor(mounts, c.path)
		if !ok || m.mountPoint != c.mount {
			t.Errorf("%s: mount %q, want %q", c.path, m.mountPoint, c.mount)
			continue
		}
		warn, err := evaluateMount(m)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v", c.path, err)
		}
		if (warn != "") != c.wantWarn || !strings.Contains(warn, c.warnMatch) {
			t.Errorf("%s: warning = %q", c.path, warn)
		}
	}
}
