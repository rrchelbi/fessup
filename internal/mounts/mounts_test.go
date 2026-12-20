package mounts

import (
	"slices"
	"testing"
)

const sample = `45 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
32 45 0:27 / /run rw,nosuid,nodev shared:12 - tmpfs tmpfs rw
76 32 0:53 / /run/user/1000 rw shared:372 - tmpfs tmpfs rw
38 45 0:7 / /dev rw,nosuid shared:2 - devtmpfs devtmpfs rw
39 38 0:25 / /dev/shm rw shared:3 - tmpfs tmpfs rw
49 45 0:23 / /proc rw shared:11 - proc proc rw
31 45 0:33 / /tmp rw,nosuid,nodev shared:18 - tmpfs tmpfs rw
35 45 7:0 / /snap/core24/1643 ro,nodev shared:21 - squashfs /dev/loop0 ro
60 45 0:40 / /home rw,relatime shared:30 - btrfs /dev/nvme0n1p3 rw,subvol=/@home
61 45 0:41 / /var/log rw,relatime shared:31 - btrfs /dev/nvme0n1p3 rw,subvol=/@log
62 45 259:1 / /boot rw shared:32 - ext4 /dev/nvme0n1p1 rw
63 62 259:4 / /boot/efi rw shared:33 - vfat /dev/nvme0n1p4 rw
64 45 0:50 / /mnt/nas rw shared:34 - nfs4 nas:/export rw
65 45 0:60 / /mnt/my\040disk rw shared:35 - ext4 /dev/sdb1 rw
66 45 0:61 / /boot rw shared:36 - ext4 /dev/sdc1 rw
`

func points(ms []Mount) []string {
	var p []string
	for _, m := range ms {
		p = append(p, m.Point)
	}
	return p
}

func TestUnderRoot(t *testing.T) {
	r := under(Parse(sample), "/")
	if r.Holding.Point != "/" || r.Holding.FSType != "ext4" {
		t.Errorf("holding = %+v", r.Holding)
	}
	// /var/log is the same btrfs as /home; the first /boot is hidden by
	// the second, so /boot/efi, mounted on the hidden one, is gone too.
	want := []string{"/tmp", "/home", "/boot", "/mnt/my disk"}
	if got := points(r.Below); !slices.Equal(got, want) {
		t.Errorf("below = %q, want %q", got, want)
	}
	skipped := []string{"/run", "/run/user/1000", "/dev", "/dev/shm", "/proc", "/snap/core24/1643", "/var/log", "/mnt/nas"}
	if !slices.Equal(r.Skipped, skipped) {
		t.Errorf("skipped = %q, want %q", r.Skipped, skipped)
	}
}

func TestUnderSubdirectory(t *testing.T) {
	r := under(Parse(sample), "/var")
	if r.Holding.Point != "/" || len(r.Below) != 1 || r.Below[0].Point != "/var/log" {
		t.Errorf("result = %+v", r)
	}
	r = under(Parse(sample), "/home/me/project")
	if r.Holding.Point != "/home" || len(r.Below) != 0 {
		t.Errorf("result = %+v", r)
	}
}

func TestParse(t *testing.T) {
	all := Parse(sample + "garbage line\n")
	if len(all) != 15 {
		t.Fatalf("parsed %d mounts", len(all))
	}
	m := all[13]
	if m.Point != "/mnt/my disk" || m.Source != "/dev/sdb1" || m.Dev != 60 {
		t.Errorf("mount = %+v", m)
	}
}
