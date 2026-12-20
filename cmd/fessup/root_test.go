package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rrchelbi/fessup/internal/report"
)

func TestRunJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"-w", "--json", "--sample", "100ms", path}, &stdout, &stderr); ec != ExitFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	var res report.Report
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	found := false
	for _, m := range res.Entries {
		found = found || m.Process.PID == os.Getpid()
	}
	if !found {
		t.Errorf("own process missing from %s", stdout.String())
	}
	if res.Growth == nil || res.Growth.Seconds < 0.1 {
		t.Errorf("growth missing or too short: %+v", res.Growth)
	}
}

func TestRunText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"--sample", "0", path}, &stdout, &stderr); ec != ExitFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	if !strings.Contains(stdout.String(), strconv.Itoa(os.Getpid())) {
		t.Errorf("own PID missing from:\n%s", stdout.String())
	}
}

func TestRunUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"a", "b"}, {"--nope", "a"}, {"--completion", "bash", "a"}, {"--completion", "tcsh"}, {"--watch"}, {"--watch", "--deleted", "a"}, {"--top", "a", "b"}, {"--top", "--watch", "a"}, {"--top", "--deleted"}, {"-x", "a"}, {"--watch", "-x", "a"}, {"--largest", "--top"}, {"-n", "3", "a"}, {"--largest", "-n", "0"}, {"--largest", "a", "b"}} {
		var stdout, stderr bytes.Buffer
		if ec := run(context.Background(), args, &stdout, &stderr); ec != ExitError {
			t.Errorf("run(%q) = %d, want %d", args, ec, ExitError)
		}
	}
}

func TestRunMissingFile(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"/nonexistent/fessup"}, &stdout, &stderr); ec != ExitError {
		t.Errorf("exit %d, want %d", ec, ExitError)
	}
}

func runExpecting(t *testing.T, want ExitCode, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), args, &stdout, &stderr); ec != want {
		t.Fatalf("run(%q) = %d, want %d: %s", args, ec, want, stderr.String())
	}
	return stdout.String()
}

func runOK(t *testing.T, args ...string) string {
	t.Helper()
	return runExpecting(t, ExitFound, args...)
}

func TestRunNothingOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out := runExpecting(t, ExitNotFound, "--sample", "0", path); !strings.Contains(out, "No process has it open.") {
		t.Errorf("output:\n%s", out)
	}
	runExpecting(t, ExitNotFound, "--json", "--sample", "0", path)

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	runOK(t, "--sample", "0", path)
	runExpecting(t, ExitNotFound, "-w", "--sample", "0", path)
}

func TestRunVersion(t *testing.T) {
	for _, flag := range []string{"--version", "-V"} {
		if out := runOK(t, flag); !strings.HasPrefix(out, "fessup ") {
			t.Errorf("%s printed %q", flag, out)
		}
	}
}

// A file named like a former subcommand must be scanned like any other.
func TestRunFileNamedLikeACommand(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"version", "help", "completion"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if out := runExpecting(t, ExitNotFound, "--sample", "0", name); !strings.Contains(out, filepath.Join(dir, name)) {
			t.Errorf("fessup %s did not scan the file:\n%s", name, out)
		}
	}
}

func TestRunCompletion(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		if out := runOK(t, "--completion", shell); !strings.Contains(out, "fessup") {
			t.Errorf("%s completion looks empty:\n%.200s", shell, out)
		}
	}
}

func TestRunDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "x.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out := runExpecting(t, ExitNotFound, "--sample", "0", dir); !strings.Contains(out, "No file under "+dir+" is held open.") {
		t.Errorf("empty directory:\n%s", out)
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var d report.Directory
	if err := json.Unmarshal([]byte(runOK(t, "--json", "--sample", "0", dir)), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Target.Path != path {
		t.Errorf("files = %+v, want %s", d.Files, path)
	}
	if out := runOK(t, "--sample", "0", dir); !strings.Contains(out, "1 file under "+dir+" held open") {
		t.Errorf("text output:\n%s", out)
	}
}

func TestRunDeleted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gone.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	runExpecting(t, ExitNotFound, "--deleted", "--sample", "0", dir)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	out := runOK(t, "--deleted", "--json", "--sample", "0", dir)
	var d report.Deleted
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if len(d.Files) != 1 || d.Files[0].Target.Path != path || d.Files[0].Reclaim == nil {
		t.Errorf("files = %+v", d.Files)
	}
	if text := runOK(t, "--deleted", "--sample", "0", dir); !strings.Contains(text, path+" (deleted,") {
		t.Errorf("text output:\n%s", text)
	}
}

func TestRunDeletedUsage(t *testing.T) {
	runExpecting(t, ExitError, "--deleted", "a", "b")
}

func TestRunMissingFileSuggestsDeleted(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run(context.Background(), []string{filepath.Join(t.TempDir(), "gone.log")}, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "fessup --deleted") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunWatchWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"--watch", t.TempDir()}, &stdout, &stderr); ec != ExitError {
		t.Fatalf("exit %d, want %d", ec, ExitError)
	}
	if !strings.Contains(stderr.String(), "--watch needs root") || strings.Contains(stderr.String(), "watching") {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

func TestRunTopWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"--top"}, &stdout, &stderr); ec != ExitError {
		t.Fatalf("exit %d, want %d", ec, ExitError)
	}
	if !strings.Contains(stderr.String(), "--top needs root") || strings.Contains(stderr.String(), "watching") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunLargest(t *testing.T) {
	dir := t.TempDir()
	big, small := filepath.Join(dir, "sub", "big.bin"), filepath.Join(dir, "small.bin")
	if err := os.MkdirAll(filepath.Dir(big), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, size := range map[string]int{big: 2 << 20, small: 4 << 10} {
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(big, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var stdout, stderr bytes.Buffer
	if ec := run(context.Background(), []string{"--largest", "--json", "-n", "5", dir}, &stdout, &stderr); ec != ExitFound {
		t.Fatalf("exit %d: %s", ec, stderr.String())
	}
	var l report.Largest
	if err := json.Unmarshal(stdout.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	if l.Scanned != 2 || len(l.Files) != 2 || l.Files[0].Path != big || l.Files[1].Path != small {
		t.Fatalf("largest = %+v, want big.bin then small.bin", l.Files)
	}
	if !slices.ContainsFunc(l.Files[0].Writers(), func(e report.Entry) bool { return e.Process.PID == os.Getpid() }) {
		t.Errorf("holders of big.bin = %+v, want this test writing to it", l.Files[0].Holders)
	}
	if l.AdviceFor != big || len(l.Advice) == 0 {
		t.Errorf("advice for %q: %+v, want how to stop the writers of big.bin", l.AdviceFor, l.Advice)
	}
	if len(l.Directories) != 2 || l.Directories[0].Path != filepath.Dir(big) || len(l.Filesystems) == 0 {
		t.Errorf("directories %+v, filesystems %+v", l.Directories, l.Filesystems)
	}

	empty := t.TempDir()
	if ec := run(context.Background(), []string{"--largest", empty}, &stdout, &stderr); ec != ExitNotFound {
		t.Errorf("on an empty directory: exit %d, want %d", ec, ExitNotFound)
	}
}
