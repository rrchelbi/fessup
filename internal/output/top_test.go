package output

import (
	"regexp"
	"strings"
	"testing"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/report"
	"github.com/rrchelbi/fessup/internal/scan"
	"github.com/rrchelbi/fessup/internal/watch"
)

func TestTextTop(t *testing.T) {
	writer := func(pid int, comm string) watch.FileWriter {
		return watch.FileWriter{Process: scan.Process{PID: pid, Comm: comm}, Origin: origin.Origin{Kind: origin.KindManual}}
	}
	toFull := 7200.0
	r := report.Top{
		Path: "/", Dev: 259<<8 | 2, Seconds: 10,
		Files: []watch.GrownFile{
			{Path: "/var/log/app.log", Size: 3 << 20, Grew: 1 << 20, BytesPerSecond: 1 << 17,
				Writers: []watch.FileWriter{writer(7, "sh"), writer(8, "a"), writer(9, "b"), writer(10, "c")}, Unidentified: 2},
			{Path: "/tmp/old.log", Deleted: true, Size: 2048, Grew: 1024, BytesPerSecond: 102.4},
			{Path: "/var/lib/db", Size: 4096},
		},
		BytesPerSecond: 1<<17 + 102.4, AvailableBytes: 1 << 30, SecondsToFull: &toFull,
		Advice: []advise.Advice{{Origin: "manual", PIDs: []int{7}, Commands: []string{"kill 7"}}},
	}

	var buf strings.Builder
	if err := TextTop(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Watched the filesystem holding / (device 259:2) for 10.0s.\n2 files grew, fastest first.\n1 more file was written without growing.\n",
		"full in about 2h 00m at 128.1 KiB/s",
		"To stop the writers of /var/log/app.log",
		"$ kill 7",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, row := range []string{
		`(?m)^128\.0 KiB/s +1\.0 MiB +3\.0 MiB +7 sh, 8 a, 9 b, \+1, 2 gone +/var/log/app\.log$`,
		`(?m)^102 B/s +1\.0 KiB +2\.0 KiB +/tmp/old\.log \(deleted\)$`,
	} {
		if !regexp.MustCompile(row).MatchString(out) {
			t.Errorf("no row matching %s in:\n%s", row, out)
		}
	}
	if strings.Contains(out, "/var/lib/db") {
		t.Errorf("lists a file that did not grow:\n%s", out)
	}
}

func TestTextTopNothingGrew(t *testing.T) {
	var buf strings.Builder
	if err := TextTop(&buf, report.Top{Path: "/", Seconds: 3, Advice: []advise.Advice{}}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "No file grew.") || strings.Contains(out, "RATE") {
		t.Errorf("output:\n%s", out)
	}
}

func TestTextTopSeveralFilesystems(t *testing.T) {
	rootFull, homeFull := 86400.0*8, 3600.0*3
	r := report.Top{
		Path: "/", Dev: 8<<8 | 2, Seconds: 10,
		Files: []watch.GrownFile{
			{Path: "/home/me/big.log", Grew: 1 << 20, BytesPerSecond: 1 << 17},
			{Path: "/var/log/app.log", Grew: 1 << 10, BytesPerSecond: 100},
		},
		Filesystems: []report.TopFilesystem{
			{MountPoint: "/", AvailableBytes: 1 << 30, BytesPerSecond: 100, SecondsToFull: &rootFull},
			{MountPoint: "/boot", AvailableBytes: 1 << 28},
			{MountPoint: "/home", AvailableBytes: 1 << 31, BytesPerSecond: 1 << 17, SecondsToFull: &homeFull},
		},
		Skipped: []watch.SkippedFS{{Path: "/mnt/odd", Error: "operation not supported"}},
		Advice:  []advise.Advice{},
	}
	var buf strings.Builder
	if err := TextTop(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Watched the filesystem holding / (device 8:2), and those mounted at /boot, /home, for 10.0s.\n",
		"Could not watch /mnt/odd: operation not supported\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, row := range []string{
		`(?m)^Disk: +/ +1\.0 GiB available, full in about 8 days at 100 B/s`,
		`(?m)^ +/home +2\.0 GiB available, full in about 3h 00m at 128\.0 KiB/s`,
	} {
		if !regexp.MustCompile(row).MatchString(out) {
			t.Errorf("no line matching %s in:\n%s", row, out)
		}
	}
	if strings.Contains(out, "/boot  ") {
		t.Errorf("a disk line for /boot, which did not grow:\n%s", out)
	}
}
