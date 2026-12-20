package report

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"golang.org/x/sys/unix"
)

func TestBuildFindsOwnWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := Build(context.Background(), path, Options{WritersOnly: true, Sample: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Entries, func(e Entry) bool { return e.Process.PID == os.Getpid() })
	if i < 0 {
		t.Fatalf("own process missing: %+v", r.Entries)
	}
	if r.Entries[i].Origin.Kind == "" {
		t.Error("origin not detected")
	}
	if !slices.ContainsFunc(r.Advice, func(a advise.Advice) bool { return slices.Contains(a.PIDs, os.Getpid()) }) {
		t.Errorf("no advice covers our own process: %+v", r.Advice)
	}
	if r.Growth == nil {
		t.Error("growth not sampled")
	}
}

func TestBuildWithoutSampling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Build(context.Background(), path, Options{})
	if err != nil || r.Growth != nil || len(r.Entries) != 0 || r.Advice == nil {
		t.Errorf("Build = %+v, %v; want no entries, no growth, empty advice", r, err)
	}
}

func TestBuildRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	_, err := Build(context.Background(), dir, Options{})
	if _, ok := errors.AsType[DirectoryError](err); !ok {
		t.Errorf("err = %v, want DirectoryError", err)
	}
}

func TestBuildMissingFile(t *testing.T) {
	if _, err := Build(context.Background(), filepath.Join(t.TempDir(), "nope"), Options{}); !os.IsNotExist(err) {
		t.Errorf("err = %v, want not-exist", err)
	}
}

func TestBuildDeleted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gone.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	d, err := BuildDeleted(context.Background(), dir, Options{Sample: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 {
		t.Fatalf("files = %+v, want only %s", d.Files, path)
	}
	r := d.Files[0]
	if r.Target.Path != path || !r.Target.Deleted || r.Growth == nil || r.Reclaim == nil {
		t.Errorf("report = %+v", r)
	}
	want := "truncate -s 0 /proc/" + strconv.Itoa(os.Getpid()) + "/fd/" + strconv.Itoa(int(f.Fd()))
	if !slices.Equal(r.Reclaim.Commands, []string{want}) {
		t.Errorf("reclaim = %q, want %q", r.Reclaim.Commands, want)
	}

	if d, err := BuildDeleted(context.Background(), dir+"-other", Options{}); err != nil || len(d.Files) != 0 {
		t.Errorf("other directory: %+v, %v", d.Files, err)
	}
}

func TestIsUnder(t *testing.T) {
	tests := []struct {
		path, dir string
		want      bool
	}{
		{"/var/log/app.log", "/var/log", true},
		{"/var/log/nginx/a.log", "/var/log", true},
		{"/var/logs/app.log", "/var/log", false},
		{"/tmp/x", "/var/log", false},
		{"/var/log/app.log", "/", true},
	}
	for _, tt := range tests {
		if got := isUnder(tt.path, tt.dir); got != tt.want {
			t.Errorf("isUnder(%q, %q) = %v", tt.path, tt.dir, got)
		}
	}
}

// appendEvery writes size bytes to path every interval until the test ends,
// reopening it each time unless f is given.
func appendEvery(t *testing.T, path string, f *os.File, size int) {
	t.Helper()
	done := make(chan struct{})
	stopped := make(chan struct{})
	t.Cleanup(func() { close(done); <-stopped })
	go func() {
		defer close(stopped)
		line := make([]byte, size)
		for {
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if f != nil {
				f.Write(line)
				continue
			}
			if g, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0); err == nil {
				g.Write(line)
				g.Close()
			}
		}
	}()
}

func TestBuildDirectory(t *testing.T) {
	dir := t.TempDir()
	held := filepath.Join(dir, "held.log")
	reopened := filepath.Join(dir, "reopened.log")
	idle := filepath.Join(dir, "idle.log")
	for _, p := range []string{held, reopened, idle} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(held, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	appendEvery(t, reopened, nil, 100)
	appendEvery(t, held, f, 10)

	d, err := BuildDirectory(context.Background(), dir, Options{Sample: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range d.Files {
		paths = append(paths, r.Target.Path)
	}
	if want := []string{reopened, held}; !slices.Equal(paths, want) {
		t.Fatalf("files = %v, want %v (fastest first, idle.log left out)", paths, want)
	}
	if len(d.Files[0].Entries) != 0 || len(d.Files[1].Entries) == 0 {
		t.Errorf("holders: reopened %d, held %d", len(d.Files[0].Entries), len(d.Files[1].Entries))
	}

	if d, err := BuildDirectory(context.Background(), dir, Options{}); err != nil || len(d.Files) != 1 || d.Files[0].Growth != nil {
		t.Errorf("without sampling: %+v, %v; want only the held file", d.Files, err)
	}
}

func mapShared(t *testing.T, path string) {
	t.Helper()
	size := os.Getpagesize()
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	mem, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Munmap(mem) })
}

func TestBuildCountsMapperAsWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	mapShared(t, path)

	r, err := Build(context.Background(), path, Options{WritersOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.Advice, func(a advise.Advice) bool { return slices.Contains(a.PIDs, os.Getpid()) }) {
		t.Errorf("no advice covers our own mapping: %+v", r)
	}
}

func TestBuildDeletedMappedOffersNoTruncate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data")
	mapShared(t, path)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	d, err := BuildDeleted(context.Background(), dir, Options{Sample: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 {
		t.Fatalf("files = %+v, want only %s", d.Files, path)
	}
	r := d.Files[0]
	if r.Reclaim == nil || len(r.Reclaim.Commands) != 0 || !slices.Equal(r.Reclaim.PIDs, []int{os.Getpid()}) {
		t.Errorf("reclaim = %+v, want a warning naming our own PID and no command", r.Reclaim)
	}
	if r.Growth == nil {
		t.Error("growth not sampled")
	}
}

func TestBuildRotatedLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "app.log")
	writer := exec.Command("sh", "-c", `exec 3>>"$0"; while :; do echo line >&3; sleep 0.05; done`, log)
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Process.Kill(); writer.Wait() })
	for {
		if fi, err := os.Stat(log); err == nil && fi.Size() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.Rename(log, log+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	old, err := Build(context.Background(), log+".1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if old.Rotation == nil || old.Rotation.Name != log || len(old.Rotation.Reopen) == 0 {
		t.Errorf("rotation of %s.1 = %+v, want %s with advice", log, old.Rotation, log)
	}

	current, err := Build(context.Background(), log, Options{Sample: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if current.Rotation != nil || len(current.RotatedAway) != 1 {
		t.Fatalf("report = %+v, want %s.1 rotated away", current, log)
	}
	away := current.RotatedAway[0]
	if away.Target.Path != log+".1" || away.Rotation == nil || away.Growth == nil || away.Growth.BytesPerSecond <= 0 {
		t.Errorf("rotated away = %+v, growth %+v", away.Target, away.Growth)
	}
	if !slices.ContainsFunc(away.Entries, func(e Entry) bool { return e.Process.PID == writer.Process.Pid }) {
		t.Errorf("writer %d missing from %+v", writer.Process.Pid, away.Entries)
	}
}
