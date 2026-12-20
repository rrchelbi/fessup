package report

import (
	"cmp"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/mounts"
	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/scan"
)

type Largest struct {
	Path        string              `json:"path"`
	Filesystems []LargestFilesystem `json:"filesystems"`
	Files       []LargestFile       `json:"files"`
	// Directories count only the files directly in them.
	Directories  []scan.LargeDirectory `json:"directories"`
	Scanned      int                   `json:"scanned"`
	ScannedBytes int64                 `json:"scanned_bytes"`
	Unreadable   int                   `json:"unreadable_dirs"`
	// DeletedHeld adds up the deleted files under Path that processes still
	// hold open: space no walk can find.
	DeletedHeld      int   `json:"deleted_held"`
	DeletedHeldBytes int64 `json:"deleted_held_bytes"`
	// AdviceFor is the largest file a process writes to, and Advice how to
	// stop its writers.
	AdviceFor string          `json:"advice_for,omitempty"`
	Advice    []advise.Advice `json:"advice"`
	// Logrotate adds a logrotate entry for the largest log none covers.
	LogrotateFor string         `json:"logrotate_for,omitempty"`
	Logrotate    *advise.Advice `json:"logrotate,omitempty"`
	Denied       int            `json:"denied"`
}

type LargestFilesystem struct {
	MountPoint     string `json:"mount_point"`
	FSType         string `json:"fs_type"`
	SizeBytes      uint64 `json:"size_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
}

type LargestFile struct {
	scan.LargeFile
	Holders []Entry `json:"holders"`
}

func (f LargestFile) Writers() []Entry {
	return slices.DeleteFunc(slices.Clone(f.Holders), func(e Entry) bool { return !e.Writes() })
}

type LargestOptions struct {
	// Count is how many files and directories to list.
	Count int
	// OneFilesystem leaves out the filesystems mounted below the path.
	OneFilesystem bool
}

// BuildLargest walks the filesystem holding path, and those mounted below it
// unless told otherwise, for the files and directories using the most space,
// and finds who holds the largest files open.
func BuildLargest(path string, opts LargestOptions) (Largest, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Largest{}, err
	}
	ms, err := mounts.Under(abs)
	if err != nil {
		ms = mounts.Result{Holding: mounts.Mount{Point: abs}}
	}
	if opts.OneFilesystem {
		for _, m := range ms.Below {
			ms.Skipped = append(ms.Skipped, m.Point)
		}
		ms.Below = nil
	}
	roots := []string{abs}
	for _, m := range ms.Below {
		roots = append(roots, m.Point)
	}
	res, err := scan.Largest(roots, ms.Skipped, opts.Count)
	if err != nil {
		return Largest{}, err
	}

	l := Largest{Path: abs, Directories: res.Directories, Scanned: res.Scanned, ScannedBytes: res.ScannedBytes,
		Unreadable: res.Unreadable, Files: []LargestFile{}, Advice: []advise.Advice{}}
	for i, m := range append([]mounts.Mount{ms.Holding}, ms.Below...) {
		at := m.Point
		if i == 0 {
			at = abs
		}
		var st unix.Statfs_t
		if unix.Statfs(at, &st) != nil {
			continue
		}
		block := uint64(cmp.Or(st.Frsize, st.Bsize))
		l.Filesystems = append(l.Filesystems, LargestFilesystem{MountPoint: cmp.Or(m.Point, abs), FSType: m.FSType,
			SizeBytes: st.Blocks * block, AvailableBytes: st.Bavail * block})
	}

	targets := make([]scan.Target, len(res.Files))
	for i, f := range res.Files {
		targets[i] = f.Target
	}
	held, denied, err := scan.Holders(targets, scan.Options{})
	if err != nil {
		return Largest{}, err
	}
	l.Denied = denied
	for i, h := range held {
		f := LargestFile{LargeFile: res.Files[i], Holders: []Entry{}}
		for _, m := range h.Matches {
			if o, err := origin.Detect(m.Process.PID); err == nil {
				f.Holders = append(f.Holders, Entry{Match: m, Origin: o})
			}
		}
		l.Files = append(l.Files, f)
	}
	l.advise()

	if deleted, err := scan.Deleted(scan.Options{}); err == nil {
		for _, f := range deleted.Files {
			if isUnder(f.Target.Path, abs) {
				l.DeletedHeld++
				l.DeletedHeldBytes += f.Target.DiskUsage
			}
		}
	}
	return l, nil
}

// advise is for the largest file being written to, and the largest log that
// nothing rotates.
func (l *Largest) advise() {
	for _, f := range l.Files {
		writers := f.Writers()
		if len(writers) == 0 {
			continue
		}
		ws := make([]advise.Writer, len(writers))
		for i, e := range writers {
			ws[i] = advise.Writer{Process: e.Process, Origin: e.Origin, Files: []string{f.Path}}
		}
		l.AdviceFor, l.Advice = f.Path, advise.For(ws)
		break
	}
	for _, f := range l.Files {
		if a, ok := advise.Unrotated(f.Path); ok {
			l.LogrotateFor, l.Logrotate = f.Path, &a
			break
		}
	}
}
