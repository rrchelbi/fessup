package output

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/growth"
	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/report"
	"github.com/rrchelbi/fessup/internal/scan"
	"github.com/rrchelbi/fessup/internal/watch"
)

func TestHumanBytes(t *testing.T) {
	tests := map[float64]string{
		0:               "0 B",
		1023:            "1023 B",
		1024:            "1.0 KiB",
		1536:            "1.5 KiB",
		1 << 20:         "1.0 MiB",
		5.5 * (1 << 30): "5.5 GiB",
		1 << 50:         "1.0 PiB",
		1 << 60:         "1024.0 PiB",
	}
	for in, want := range tests {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestApprox(t *testing.T) {
	tests := map[float64]string{
		30:             "under a minute",
		600:            "about 10 minutes",
		9*3600 + 34*60: "about 9h 34m",
		5 * 86400:      "about 5 days",
		1e15:           "about 11574074074 days",
	}
	for in, want := range tests {
		if got := approx(in); got != want {
			t.Errorf("approx(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestTextEscapesCommandLine(t *testing.T) {
	var buf strings.Builder
	r := report.Report{Entries: []report.Entry{{Match: scan.Match{
		Process: scan.Process{PID: 7, Cmdline: []string{"python3", "-c", "a\n\tb"}},
		Handles: []scan.Handle{{FD: 3, Mode: scan.ModeWrite}},
	}}}}
	if err := Text(&buf, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `python3 -c a\n\tb`) {
		t.Errorf("command not escaped:\n%s", buf.String())
	}
}

func TestTextShowsMappingAndWhyNotToTruncate(t *testing.T) {
	var buf strings.Builder
	r := report.Report{
		Target: scan.Target{Path: "/var/lib/db/data", Deleted: true},
		Entries: []report.Entry{{Match: scan.Match{
			Process: scan.Process{PID: 7, User: "db", Cmdline: []string{"dbd"}},
			Handles: []scan.Handle{},
			Mapped:  &scan.Mapped{Regions: 1, Bytes: 4096, Writable: true},
		}}},
		Growth:  &growth.Result{Seconds: 1},
		Reclaim: new(advise.NoReclaim([]int{7})),
	}
	if err := Text(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !regexp.MustCompile(`(?m)^7 +0 +db +mem +rw \(shared\) +\? `).MatchString(out) {
		t.Errorf("no mapping row:\n%s", out)
	}
	if strings.Contains(out, "truncate -s") || strings.Contains(out, "Or, to free") {
		t.Errorf("suggests truncating a mapped file:\n%s", out)
	}
}

func TestTextWatch(t *testing.T) {
	at := time.Date(2026, 12, 14, 15, 4, 5, 0, time.Local)
	cron := origin.Origin{Kind: origin.KindCron, Chain: []origin.Ancestor{{PID: 9, Comm: "cron"}}}
	r := report.Watch{Path: "/var/log", IsDir: true, Seconds: 12, Writers: []report.WatchedWriter{{
		Writer: watch.Writer{
			Process: scan.Process{PID: 7, PPID: 6, User: "root", Cmdline: []string{"sh", "-c", "date >> /var/log/x.log"}},
			Origin:  cron, Files: []string{"/var/log/x.log"}, First: at, Last: at,
		},
		Exited: true,
	}}, Unidentified: 2, UnidentifiedFiles: []watch.UnidentifiedFile{{
		File: "/var/log/y.log", Writers: 2, OpenedBy: []watch.Opener{{
			Process: scan.Process{PID: 8, User: "root", Cmdline: []string{"sh", "flicker.sh"}},
			Origin:  cron,
		}},
	}}}

	var buf strings.Builder
	if err := TextWatch(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"1 process wrote to /var/log in 12.0s.",
		"2 more exited before",
		"inherited y.log from a process that opened it:\n  PID 8 (root, cron): sh flicker.sh\n",
		"FILES",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if !regexp.MustCompile(`(?m)^7 +6 +root +15:04:05 +15:04:05 +exited +cron +x\.log +sh -c date`).MatchString(out) {
		t.Errorf("no row for the writer:\n%s", out)
	}

	buf.Reset()
	if err := WatchedLine(&buf, r.Writers[0].Writer); err != nil {
		t.Fatal(err)
	}
	if want := "15:04:05  PID 7 (root, cron) /var/log/x.log: sh -c date >> /var/log/x.log\n"; buf.String() != want {
		t.Errorf("WatchedLine = %q, want %q", buf.String(), want)
	}
}

func TestTextRotated(t *testing.T) {
	manual := origin.Origin{Kind: origin.KindManual}
	old := report.Report{
		Target: scan.Target{Path: "/var/log/app.log.1"},
		Entries: []report.Entry{{Match: scan.Match{
			Process: scan.Process{PID: 7, User: "app", Cmdline: []string{"appd"}},
			Handles: []scan.Handle{{FD: 3, Mode: scan.ModeWrite, Append: true}},
		}, Origin: manual}},
		Advice: []advise.Advice{{Origin: "manual", PIDs: []int{7}, Commands: []string{"kill 7"}}},
		Rotation: &report.Rotation{Name: "/var/log/app.log", Reopen: []advise.Advice{
			{Origin: "manual", PIDs: []int{7}, Commands: []string{"kill -HUP 7"}},
			{Origin: "logrotate", PIDs: []int{}, Commands: []string{}, Notes: []string{"Add copytruncate"}},
		}},
	}
	current := report.Report{Target: scan.Target{Path: "/var/log/app.log"}, Entries: []report.Entry{},
		Advice: []advise.Advice{}, RotatedAway: []report.Report{old}}

	var buf strings.Builder
	if err := Text(&buf, current); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"No process has it open.\n\nIt was rotated, but processes still write to the file that had its name before:\n",
		"/var/log/app.log.1 (device",
		"Rotated: /var/log/app.log is another file now, but the writers below still write to this one.",
		"To make them write to /var/log/app.log instead (fessup has not run any of these):\n\n  manual, PID 7\n    $ kill -HUP 7\n\n  logrotate\n    Add copytruncate\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "To stop it") || strings.Contains(out, "$ kill 7") {
		t.Errorf("suggests stopping a writer that only needs to reopen its log:\n%s", out)
	}
}
