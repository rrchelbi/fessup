package report

import (
	"testing"

	"github.com/rrchelbi/fessup/internal/mounts"
	"github.com/rrchelbi/fessup/internal/watch"
)

func TestTopFilesystemsAddsUpEach(t *testing.T) {
	ms := mounts.Result{
		Holding: mounts.Mount{Point: "/", FSType: "ext4"},
		Below:   []mounts.Mount{{Point: "/home", FSType: "btrfs"}, {Point: "/srv", FSType: "xfs"}},
	}
	res := watch.FilesystemResult{
		Watched: []watch.WatchedFS{
			{Path: "/var", Dev: 1, AvailableBytes: 1000},
			{Path: "/home", Dev: 2, AvailableBytes: 2000},
			{Path: "/srv", Dev: 3, AvailableBytes: 3000},
		},
		Files: []watch.GrownFile{
			{Path: "/var/log/a.log", Dev: 1, BytesPerSecond: 10},
			{Path: "/home/me/b.log", Dev: 2, BytesPerSecond: 20},
			// A btrfs subvolume has a device number of its own.
			{Path: "/home/me/sub/c.log", Dev: 99, BytesPerSecond: 5},
			{Path: "/opt/d.log", Dev: 98, BytesPerSecond: 1},
		},
	}
	fss := topFilesystems(res, ms)
	want := []struct {
		point string
		rate  float64
	}{{"/", 11}, {"/home", 25}, {"/srv", 0}}
	for i, w := range want {
		if fss[i].MountPoint != w.point || fss[i].BytesPerSecond != w.rate {
			t.Errorf("filesystem %d = %+v, want %s at %v", i, fss[i], w.point, w.rate)
		}
	}
	if fss[1].SecondsToFull == nil || *fss[1].SecondsToFull != 80 || fss[2].SecondsToFull != nil {
		t.Errorf("to full: %v, %v", fss[1].SecondsToFull, fss[2].SecondsToFull)
	}
	if fss[0].FSType != "ext4" || fss[1].FSType != "btrfs" {
		t.Errorf("types: %q, %q", fss[0].FSType, fss[1].FSType)
	}
}
