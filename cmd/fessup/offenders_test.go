//go:build integration

// These tests start the scripts in offenders/ and check what fessup says
// about them. They start user services and containers, so they only run
// with: go test -tags integration ./cmd/fessup
// The cron test also edits your crontab and needs FESSUP_TEST_CRON=1.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/report"
	"github.com/rrchelbi/fessup/internal/watch"
)

func offender(name string) string {
	path, err := filepath.Abs(filepath.Join("..", "..", "offenders", name))
	if err != nil {
		panic(err)
	}
	return path
}

func uniqueName() string {
	return "fessup-offender-" + strconv.Itoa(os.Getpid())
}

func logFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "offender.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func startBackground(t *testing.T, script, log string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(offender(script), log)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

func runSetup(t *testing.T, script string, args ...string) {
	t.Helper()
	cmd := exec.Command(offender(script), args...)
	cmd.Env = append(os.Environ(), "FESSUP_OFFENDER="+uniqueName())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("%s: %v\n%s", script, err, out)
	}
}

func waitUntilWritten(t *testing.T, path string, within time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
			return
		}
	}
	t.Fatalf("nothing was written to %s within %s", path, within)
}

func fessup(t *testing.T, args ...string) report.Report {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), append([]string{"--json", "--sample", "1s"}, args...), &stdout, &stderr); ec != ExitFound && ec != ExitNotFound {
		t.Fatalf("fessup %v: exit %d: %s", args, ec, stderr.String())
	}
	var r report.Report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
		t.Fatalf("fessup output is not JSON: %v", err)
	}
	return r
}

func entryFor(t *testing.T, r report.Report, kind origin.Kind) report.Entry {
	t.Helper()
	for _, e := range r.Entries {
		if e.Origin.Kind == kind {
			return e
		}
	}
	t.Fatalf("no writer of kind %s in %+v", kind, r.Entries)
	return report.Entry{}
}

func adviceWith(t *testing.T, r report.Report, command string, note string) {
	t.Helper()
	i := slices.IndexFunc(r.Advice, func(a advise.Advice) bool {
		return slices.ContainsFunc(a.Commands, func(c string) bool { return strings.Contains(c, command) })
	})
	if i < 0 {
		t.Fatalf("no advice runs %q: %+v", command, r.Advice)
	}
	if note == "" {
		return
	}
	if !slices.ContainsFunc(r.Advice[i].Notes, func(n string) bool { return strings.Contains(n, note) }) {
		t.Errorf("advice %+v has no note about %q", r.Advice[i], note)
	}
}

func TestSteadyWriter(t *testing.T) {
	log := logFile(t)
	cmd := startBackground(t, "steady.sh", log)
	waitUntilWritten(t, log, 5*time.Second)

	r := fessup(t, "-w", log)
	i := slices.IndexFunc(r.Entries, func(e report.Entry) bool { return e.Process.PID == cmd.Process.Pid })
	if i < 0 {
		t.Fatalf("steady.sh (PID %d) not found: %+v", cmd.Process.Pid, r.Entries)
	}
	// steady.sh is our child, so it shares our cgroup and parent chain: on a
	// laptop that makes it a manual run, on a CI runner part of the runner's
	// service.
	want, err := origin.Detect(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Entries[i].Origin.String(); got != want.String() {
		t.Errorf("origin = %q, want %q like the test itself", got, want)
	}
	if r.Growth == nil || r.Growth.BytesPerSecond <= 0 || !r.Growth.IsActive(cmd.Process.Pid, 3) {
		t.Errorf("growth = %+v, want steady.sh active", r.Growth)
	}
	if !slices.ContainsFunc(r.Advice, func(a advise.Advice) bool {
		return slices.Contains(a.PIDs, cmd.Process.Pid) && len(a.Commands) > 0
	}) {
		t.Errorf("no advice covers steady.sh: %+v", r.Advice)
	}
}

func TestReopeningWriter(t *testing.T) {
	log := logFile(t)
	startBackground(t, "reopen.sh", log)
	waitUntilWritten(t, log, 5*time.Second)

	if r := fessup(t, log); r.Growth == nil || r.Growth.BytesPerSecond <= 0 {
		t.Errorf("growth = %+v, want the file to grow", r.Growth)
	}
}

func TestServiceWithRestartAlways(t *testing.T) {
	log := logFile(t)
	runSetup(t, "service.sh", log)
	t.Cleanup(func() { exec.Command("systemctl", "--user", "stop", uniqueName()).Run() })
	waitUntilWritten(t, log, 5*time.Second)

	r := fessup(t, "-w", log)
	if e := entryFor(t, r, origin.KindUserService); e.Origin.Unit != uniqueName()+".service" {
		t.Errorf("unit = %q", e.Origin.Unit)
	}
	adviceWith(t, r, "systemctl --user stop "+uniqueName()+".service", "Restart=always")
}

func TestDockerContainer(t *testing.T) {
	if exec.Command("docker", "image", "inspect", "alpine:3").Run() != nil {
		t.Skip("docker or the alpine:3 image is not available")
	}
	log := logFile(t)
	runSetup(t, "container.sh", log)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", uniqueName()).Run() })
	waitUntilWritten(t, log, 15*time.Second)

	r := fessup(t, "-w", log)
	if e := entryFor(t, r, origin.KindContainer); e.Origin.Runtime != "docker" {
		t.Errorf("runtime = %q", e.Origin.Runtime)
	}
	adviceWith(t, r, "docker stop "+uniqueName(), "Restart policy always")
}

func TestCronJob(t *testing.T) {
	if os.Getenv("FESSUP_TEST_CRON") != "1" {
		t.Skip("edits your crontab; set FESSUP_TEST_CRON=1 to run")
	}
	log := logFile(t)
	runSetup(t, "cron.sh", "install", log)
	t.Cleanup(func() { exec.Command(offender("cron.sh"), "remove").Run() })
	waitUntilWritten(t, log, 70*time.Second)

	r := fessup(t, "-w", log)
	entryFor(t, r, origin.KindCron)
	adviceWith(t, r, "crontab -e", "fessup-offender")
}

func TestDeletedLog(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "offender.log")
	cmd := startBackground(t, "deleter.sh", log)
	waitUntilHeldDeleted(t, cmd.Process.Pid, 3, 5*time.Second)

	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"--deleted", "--json", "--sample", "1s", dir}, &stdout, &stderr); ec != ExitFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	var d report.Deleted
	if err := json.Unmarshal(stdout.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Target.Path != log {
		t.Fatalf("files = %+v, want only %s", d.Files, log)
	}
	r := d.Files[0]
	if r.Growth == nil || r.Growth.BytesPerSecond <= 0 {
		t.Errorf("growth = %+v, want the deleted file to grow", r.Growth)
	}
	want := "truncate -s 0 /proc/" + strconv.Itoa(cmd.Process.Pid) + "/fd/3"
	if r.Reclaim == nil || !slices.Equal(r.Reclaim.Commands, []string{want}) {
		t.Errorf("reclaim = %+v, want %q", r.Reclaim, want)
	}
}

func waitUntilHeldDeleted(t *testing.T, pid, fd int, within time.Duration) {
	t.Helper()
	link := filepath.Join("/proc", strconv.Itoa(pid), "fd", strconv.Itoa(fd))
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if target, err := os.Readlink(link); err == nil && strings.HasSuffix(target, " (deleted)") {
			return
		}
	}
	t.Fatalf("PID %d did not hold a deleted file on fd %d within %s", pid, fd, within)
}

func TestDirectoryOfWriters(t *testing.T) {
	dir := t.TempDir()
	steady := filepath.Join(dir, "steady.log")
	reopened := filepath.Join(dir, "logs", "reopen.log")
	if err := os.MkdirAll(filepath.Dir(reopened), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := startBackground(t, "steady.sh", steady)
	startBackground(t, "reopen.sh", reopened)
	waitUntilWritten(t, steady, 5*time.Second)
	waitUntilWritten(t, reopened, 5*time.Second)

	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"--json", "--sample", "1s", dir}, &stdout, &stderr); ec != ExitFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	var d report.Directory
	if err := json.Unmarshal(stdout.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	byPath := map[string]report.Report{}
	for _, r := range d.Files {
		byPath[r.Target.Path] = r
	}
	if r, ok := byPath[steady]; !ok || len(r.Entries) == 0 || r.Entries[0].Process.PID != cmd.Process.Pid {
		t.Errorf("steady.sh's log: %+v", r)
	}
	if r, ok := byPath[reopened]; !ok || len(r.Entries) != 0 || r.Growth == nil || r.Growth.BytesPerSecond <= 0 {
		t.Errorf("reopen.sh's log should grow with no holder: %+v", r)
	}
}

func TestMappedWriter(t *testing.T) {
	log := logFile(t)
	cmd := startBackground(t, "mapper.py", log)

	var mapped *report.Entry
	for deadline := time.Now().Add(5 * time.Second); mapped == nil && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		r := fessup(t, "-w", log)
		if i := slices.IndexFunc(r.Entries, func(e report.Entry) bool {
			return e.Process.PID == cmd.Process.Pid && e.Mapped != nil
		}); i >= 0 {
			mapped = &r.Entries[i]
			if !slices.ContainsFunc(r.Advice, func(a advise.Advice) bool { return slices.Contains(a.PIDs, cmd.Process.Pid) }) {
				t.Errorf("no advice stops mapper.py: %+v", r.Advice)
			}
		}
	}
	if mapped == nil {
		t.Fatalf("mapper.py (PID %d) not found mapping %s", cmd.Process.Pid, log)
	}
	if !mapped.Mapped.Writable || mapped.Mapped.Bytes != 1<<20 {
		t.Errorf("mapped = %+v, want 1 MiB shared and writable", mapped.Mapped)
	}
}

// Needs root, for fanotify; CI runs it with sudo through task test:root.
func TestWatchShortLivedWriter(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	log := logFile(t)
	cmd := startBackground(t, "flicker.sh", log)

	var stdout, stderr bytes.Buffer
	ec := run(context.Background(), []string{"--watch", "--json", "--sample", "2s", log}, &stdout, &stderr)
	if ec != ExitFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	var w report.Watch
	if err := json.Unmarshal(stdout.Bytes(), &w); err != nil {
		t.Fatal(err)
	}
	// Each date runs in a fresh child of flicker.sh, so the writers differ
	// but all share it as their parent. flicker.sh opens the log and date
	// inherits it, so on a busy machine date can exit before fessup looks
	// at it; then flicker.sh must be named as the log's opener.
	if caught := len(w.Writers) + w.Unidentified; caught < 3 {
		lines, _ := os.ReadFile(log)
		t.Fatalf("caught %d writers in %.1fs (unidentified %d, overflowed %t, %d lines in the log by now), want one per line: %+v",
			caught, w.Seconds, w.Unidentified, w.Overflowed, bytes.Count(lines, []byte("\n")), w.Writers)
	}
	for _, wr := range w.Writers {
		if wr.Process.PPID != cmd.Process.Pid || !slices.Equal(wr.Files, []string{log}) {
			t.Errorf("writer = %+v, want a child of flicker.sh (PID %d)", wr, cmd.Process.Pid)
		}
	}
	if len(w.Writers) > 0 && !slices.ContainsFunc(w.Writers, func(wr report.WatchedWriter) bool { return wr.Exited }) {
		t.Error("no writer is reported as exited")
	}
	if w.Unidentified > 0 {
		openedByFlicker := func(u watch.UnidentifiedFile) bool {
			return u.File == log && slices.ContainsFunc(u.OpenedBy, func(o watch.Opener) bool { return o.Process.PID == cmd.Process.Pid })
		}
		if !slices.ContainsFunc(w.UnidentifiedFiles, openedByFlicker) {
			t.Errorf("unidentified files = %+v, want %s opened by flicker.sh (PID %d)", w.UnidentifiedFiles, log, cmd.Process.Pid)
		}
	}
}

func TestWatchTopFindsSteadyWriter(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	log := logFile(t)
	cmd := startBackground(t, "steady.sh", log)
	waitUntilWritten(t, log, 5*time.Second)

	var stdout, stderr bytes.Buffer
	ec := run(context.Background(), []string{"--top", "--json", "--sample", "2s", filepath.Dir(log)}, &stdout, &stderr)
	if ec != ExitFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	var top report.Top
	if err := json.Unmarshal(stdout.Bytes(), &top); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(top.Files, func(f watch.GrownFile) bool { return f.Path == log })
	if i < 0 {
		t.Fatalf("%s not among the %d files written to", log, len(top.Files))
	}
	f := top.Files[i]
	if f.Grew == 0 || !slices.ContainsFunc(f.Writers, func(w watch.FileWriter) bool { return w.Process.PID == cmd.Process.Pid }) {
		t.Errorf("file = %+v, want growth written by steady.sh (PID %d)", f, cmd.Process.Pid)
	}
	if top.SecondsToFull == nil || top.AvailableBytes == 0 {
		t.Errorf("disk: available %d, to full %v", top.AvailableBytes, top.SecondsToFull)
	}
}

func TestRotatedLog(t *testing.T) {
	log := logFile(t)
	cmd := startBackground(t, "rotated.sh", log)
	waitUntilWritten(t, log+".1", 5*time.Second)
	pid := cmd.Process.Pid

	current := fessup(t, "-w", log)
	if len(current.Entries) != 0 || len(current.RotatedAway) != 1 {
		t.Fatalf("report on %s = %+v, want no writer and %s.1 rotated away", log, current, log)
	}
	old := current.RotatedAway[0]
	if old.Target.Path != log+".1" || old.Growth == nil || old.Growth.BytesPerSecond <= 0 {
		t.Errorf("rotated away = %s, growth %+v", old.Target.Path, old.Growth)
	}
	if old.Rotation == nil || old.Rotation.Name != log {
		t.Fatalf("rotation = %+v, want %s", old.Rotation, log)
	}
	// rotated.sh shares the test's origin: on a CI runner, the runner's
	// service, which is reloaded or restarted rather than sent SIGHUP.
	own, err := origin.Detect(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	reopen := report.Report{Advice: old.Rotation.Reopen}
	if own.Kind == origin.KindService || own.Kind == origin.KindUserService {
		adviceWith(t, reopen, "systemctl", "")
	} else {
		adviceWith(t, reopen, "kill -HUP "+strconv.Itoa(pid), "handles SIGHUP")
	}

	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitUntilWritten(t, log, 5*time.Second)
	r := fessup(t, "-w", log)
	if !slices.ContainsFunc(r.Entries, func(e report.Entry) bool { return e.Process.PID == pid }) || len(r.RotatedAway) != 0 {
		t.Errorf("after SIGHUP, report on %s = %+v, want rotated.sh writing to it", log, r)
	}
}

// adviceFrom finds the advice whose origin starts with prefix.
func adviceFrom(t *testing.T, r report.Report, prefix string) advise.Advice {
	t.Helper()
	i := slices.IndexFunc(r.Advice, func(a advise.Advice) bool { return strings.HasPrefix(a.Origin, prefix) })
	if i < 0 {
		t.Fatalf("no advice for %q: %+v", prefix, r.Advice)
	}
	return r.Advice[i]
}

func noAdviceRuns(t *testing.T, r report.Report, command string) {
	t.Helper()
	for _, a := range r.Advice {
		if slices.ContainsFunc(a.Commands, func(c string) bool { return strings.Contains(c, command) }) {
			t.Errorf("advice %+v runs %q", a, command)
		}
	}
}

// dockerd writes the container's log, under /var/lib/docker, which only root
// can read.
func TestDockerLogAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if exec.Command("docker", "image", "inspect", "alpine:3").Run() != nil {
		t.Skip("docker or the alpine:3 image is not available")
	}
	name := uniqueName()
	cmd := exec.Command(offender("chatty-container.sh"))
	cmd.Env = append(os.Environ(), "FESSUP_OFFENDER="+name)
	out, err := cmd.Output()
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	if err != nil {
		t.Fatalf("chatty-container.sh: %v", err)
	}
	log := strings.TrimSpace(string(out))
	waitUntilWritten(t, log, 15*time.Second)

	r := fessup(t, "-w", log)
	if e := entryFor(t, r, origin.KindService); e.Process.Comm != "dockerd" {
		t.Errorf("writer = %+v, want dockerd", e.Process)
	}
	a := adviceFrom(t, r, "log of docker "+name)
	if !slices.Contains(a.Commands, "docker stop "+name) || !slices.Contains(a.Commands, "truncate -s 0 "+log) {
		t.Errorf("commands = %q, want docker stop %s and truncate -s 0 %s", a.Commands, name, log)
	}
	if !slices.ContainsFunc(a.Notes, func(n string) bool { return strings.Contains(n, "no size limit") }) {
		t.Errorf("notes = %q, want one about its size limit", a.Notes)
	}
	noAdviceRuns(t, r, "systemctl stop docker")
}

func activeJournal(t *testing.T) string {
	t.Helper()
	id, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		t.Skip("no machine ID")
	}
	for _, dir := range []string{"/var/log/journal", "/run/log/journal"} {
		path := filepath.Join(dir, strings.TrimSpace(string(id)), "system.journal")
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	t.Skip("no system journal")
	return ""
}

func TestJournalAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	journal := activeJournal(t)
	unit := uniqueName() + ".service"
	cmd := exec.Command(offender("chatty-service.sh"))
	cmd.Env = append(os.Environ(), "FESSUP_OFFENDER="+uniqueName())
	out, err := cmd.CombinedOutput()
	t.Cleanup(func() { exec.Command("systemctl", "stop", unit).Run() })
	if err != nil {
		t.Fatalf("chatty-service.sh: %v\n%s", err, out)
	}
	time.Sleep(3 * time.Second)

	r := fessup(t, "-w", journal)
	j := adviceFrom(t, r, "journal, written by systemd-journald")
	if !slices.ContainsFunc(j.Commands, func(c string) bool { return strings.HasPrefix(c, "journalctl --rotate --vacuum-size=") }) {
		t.Errorf("commands = %q, want journalctl --vacuum-size", j.Commands)
	}
	if !slices.ContainsFunc(j.Notes, func(n string) bool { return strings.Contains(n, "Logging most in the last minute: "+unit) }) {
		t.Errorf("notes = %q, want %s logging most", j.Notes, unit)
	}
	s := adviceFrom(t, r, "service "+unit+", which logs most")
	if !slices.Contains(s.Commands, "systemctl stop "+unit) {
		t.Errorf("commands = %q, want systemctl stop %s", s.Commands, unit)
	}
	noAdviceRuns(t, r, "systemd-journald")
}

func topJSON(t *testing.T, args ...string) report.Top {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), append([]string{"--top", "--json", "--sample", "2s"}, args...), &stdout, &stderr); ec != ExitFound && ec != ExitNotFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	var top report.Top
	if err := json.Unmarshal(stdout.Bytes(), &top); err != nil {
		t.Fatal(err)
	}
	return top
}

// A filesystem mounted below the path is watched too, unless -x.
func TestTopCrossesMountsAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	parent := t.TempDir()
	mnt := filepath.Join(parent, "mnt")
	if err := os.Mkdir(mnt, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=16m", "fessup-test", mnt).CombinedOutput(); err != nil {
		t.Fatalf("mount: %v\n%s", err, out)
	}
	t.Cleanup(func() { exec.Command("umount", "-l", mnt).Run() })
	log := filepath.Join(mnt, "app.log")
	cmd := startBackground(t, "steady.sh", log)
	waitUntilWritten(t, log, 5*time.Second)

	top := topJSON(t, parent)
	i := slices.IndexFunc(top.Files, func(f watch.GrownFile) bool { return f.Path == log })
	if i < 0 {
		t.Fatalf("%s not among the files written to: %+v", log, top.Files)
	}
	if !slices.ContainsFunc(top.Files[i].Writers, func(w watch.FileWriter) bool { return w.Process.PID == cmd.Process.Pid }) {
		t.Errorf("writers = %+v, want steady.sh (PID %d)", top.Files[i].Writers, cmd.Process.Pid)
	}
	j := slices.IndexFunc(top.Filesystems, func(fs report.TopFilesystem) bool { return fs.MountPoint == mnt })
	if j < 1 || top.Filesystems[j].FSType != "tmpfs" || top.Filesystems[j].BytesPerSecond <= 0 || top.Filesystems[j].SecondsToFull == nil {
		t.Errorf("filesystems = %+v, want %s growing", top.Filesystems, mnt)
	}

	top = topJSON(t, "-x", parent)
	if len(top.Filesystems) != 1 || slices.ContainsFunc(top.Files, func(f watch.GrownFile) bool { return f.Path == log }) {
		t.Errorf("with -x: filesystems %+v, files %+v; want only the one holding %s", top.Filesystems, top.Files, parent)
	}
}
