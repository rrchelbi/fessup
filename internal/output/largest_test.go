package output

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/report"
	"github.com/rrchelbi/fessup/internal/scan"
)

func TestTextLargest(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	holder := func(pid int, comm string, mode scan.Mode) report.Entry {
		return report.Entry{Match: scan.Match{Process: scan.Process{PID: pid, Comm: comm}, Handles: []scan.Handle{{FD: 3, Mode: mode}}},
			Origin: origin.Origin{Kind: origin.KindManual}}
	}
	file := func(path string, used int64, modified time.Time, holders ...report.Entry) report.LargestFile {
		return report.LargestFile{LargeFile: scan.LargeFile{Target: scan.Target{Path: path, DiskUsage: used}, Modified: modified},
			Holders: append([]report.Entry{}, holders...)}
	}
	l := report.Largest{
		Path: "/", Scanned: 412331, ScannedBytes: 38 << 30, Unreadable: 3,
		Filesystems: []report.LargestFilesystem{
			{MountPoint: "/", SizeBytes: 50 << 30, AvailableBytes: 1 << 30},
			{MountPoint: "/home", SizeBytes: 200 << 30, AvailableBytes: 100 << 30},
		},
		Files: []report.LargestFile{
			file("/var/log/app.log", 12<<30, now.Add(-2*time.Minute), holder(812, "app", scan.ModeWrite), holder(900, "tail", scan.ModeRead)),
			file("/home/me/disk.img", 8<<30, now.AddDate(-1, 0, 0)),
		},
		Directories:      []scan.LargeDirectory{{Path: "/var/log", Files: 31, DiskUsage: 13 << 30}},
		DeletedHeld:      2,
		DeletedHeldBytes: 3 << 30,
		AdviceFor:        "/var/log/app.log",
		Advice:           []advise.Advice{{Origin: "manual", PIDs: []int{812}, Commands: []string{"kill 812"}}},
	}
	var buf strings.Builder
	if err := textLargest(&buf, l, now); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Looked through 412,331 files using 38.0 GiB under /, including the filesystems mounted at /home.\n",
		"3 directories could not be read",
		"2 files deleted but still held open use 3.0 GiB more, which no walk can find: fessup --deleted / lists them.",
		"To stop the writers of /var/log/app.log",
		"$ kill 812",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, row := range []string{
		`(?m)^12\.0 GiB +2 minutes ago +812 app \(w\), 900 tail +/var/log/app\.log$`,
		`(?m)^8\.0 GiB +2025-12-19 +- +/home/me/disk\.img$`,
		`(?m)^13\.0 GiB +31 +/var/log$`,
		`(?m)^Disk: +/ +1\.0 GiB available of 50\.0 GiB$`,
		`(?m)^ +/home +100\.0 GiB available of 200\.0 GiB$`,
	} {
		if !regexp.MustCompile(row).MatchString(out) {
			t.Errorf("no line matching %s in:\n%s", row, out)
		}
	}
}
