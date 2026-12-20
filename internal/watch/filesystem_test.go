package watch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRecordCountsGrowthAcrossTruncation(t *testing.T) {
	fw := newFSWatcher()
	key := fileKey{1, 2}
	for _, size := range []int64{10, 30, 5, 25} {
		fw.record(key, "/var/log/app.log", size, 100)
	}
	fw.record(key, "/var/log/app.log", 40, 101)

	r := fw.result(2 * time.Second)
	if len(r.Files) != 1 {
		t.Fatalf("files = %+v, want one", r.Files)
	}
	f := r.Files[0]
	if f.Grew != 55 || f.Size != 40 || f.ModifyEvents != 5 || f.BytesPerSecond != 27.5 {
		t.Errorf("grew %d, size %d, events %d, rate %v; want 55, 40, 5, 27.5", f.Grew, f.Size, f.ModifyEvents, f.BytesPerSecond)
	}
	if f.Unidentified != 2 || len(f.Writers) != 0 {
		t.Errorf("writers %+v, unidentified %d; want 2 unidentified", f.Writers, f.Unidentified)
	}
}

func TestRecordMarksDeletedFiles(t *testing.T) {
	fw := newFSWatcher()
	fw.record(fileKey{1, 2}, "/tmp/x.log (deleted)", 1, 100)
	if f := fw.result(time.Second).Files[0]; f.Path != "/tmp/x.log" || !f.Deleted {
		t.Errorf("file = %+v, want /tmp/x.log, deleted", f)
	}
}

func TestResultPutsFastestGrowingFirst(t *testing.T) {
	fw := newFSWatcher()
	for i, grow := range []int64{5, 50, 0, 20} {
		key := fileKey{1, uint64(i)}
		fw.record(key, "/f"+string(rune('a'+i)), 0, 100)
		fw.record(key, "/f"+string(rune('a'+i)), grow, 100)
	}
	var order []string
	for _, f := range fw.result(time.Second).Files {
		order = append(order, f.Path)
	}
	if want := []string{"/fb", "/fd", "/fa", "/fc"}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

func TestIdentifyNamesTheWriter(t *testing.T) {
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.Process.Kill(); child.Wait() })
	pid := child.Process.Pid

	fw := newFSWatcher()
	for range 2 {
		fw.record(fileKey{1, 2}, "/x", 1, pid)
		fw.identify(pid)
	}
	fw.identifying.Wait()
	f := fw.result(time.Second).Files[0]
	if len(f.Writers) != 1 || f.Writers[0].Process.Comm != "sleep" || f.Writers[0].Origin.Kind == "" || f.Unidentified != 0 {
		t.Errorf("writers = %+v, unidentified %d; want sleep once", f.Writers, f.Unidentified)
	}
}

func TestFilesystemWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	_, err := Filesystem(context.Background(), []string{t.TempDir()}, time.Millisecond, nil)
	if !errors.Is(err, ErrNeedsRoot) {
		t.Errorf("err = %v, want ErrNeedsRoot", err)
	}
}

func TestWatchFilesystemFindsGrowingFile(t *testing.T) {
	needRoot(t)
	log := filepath.Join(t.TempDir(), "deep", "er", "x.log")
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	done := make(chan FilesystemResult)
	go func() {
		r, err := Filesystem(context.Background(), []string{filepath.Dir(log)}, 2*time.Second, nil)
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	time.Sleep(500 * time.Millisecond)
	for range 5 {
		if err := exec.Command("sh", "-c", "date >> "+log).Run(); err != nil {
			t.Fatal(err)
		}
	}

	r := <-done
	i := slices.IndexFunc(r.Files, func(f GrownFile) bool { return f.Path == log })
	if i < 0 {
		t.Fatalf("%s not found among %d files", log, len(r.Files))
	}
	if f := r.Files[i]; f.Grew == 0 || len(f.Writers)+f.Unidentified == 0 {
		t.Errorf("file = %+v, want growth and writers", f)
	}
	if r.Dev == 0 || r.AvailableBytes == 0 {
		t.Errorf("dev %d, available %d", r.Dev, r.AvailableBytes)
	}
}
