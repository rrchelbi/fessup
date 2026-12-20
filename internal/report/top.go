package report

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/mounts"
	"github.com/rrchelbi/fessup/internal/proc"
	"github.com/rrchelbi/fessup/internal/watch"
)

type Top struct {
	Path        string            `json:"path"`
	Dev         uint64            `json:"dev"`
	Seconds     float64           `json:"seconds"`
	Interrupted bool              `json:"interrupted"`
	Files       []watch.GrownFile `json:"files"`
	// BytesPerSecond, AvailableBytes and SecondsToFull are those of the
	// filesystem holding Path; Filesystems has them for each one watched.
	BytesPerSecond float64  `json:"bytes_per_second"`
	AvailableBytes uint64   `json:"available_bytes"`
	SecondsToFull  *float64 `json:"seconds_to_full,omitempty"`
	// Filesystems are those watched: the one holding Path first, then those
	// mounted below it.
	Filesystems []TopFilesystem   `json:"filesystems"`
	Skipped     []watch.SkippedFS `json:"skipped,omitempty"`
	// Advice is for the writers of the file that grew most.
	Advice []advise.Advice `json:"advice"`
	// Logrotate adds the logrotate entry the file that grew most has none of.
	Logrotate  *advise.Advice `json:"logrotate,omitempty"`
	Overflowed bool           `json:"overflowed"`
}

type TopFilesystem struct {
	MountPoint     string   `json:"mount_point"`
	FSType         string   `json:"fs_type"`
	Dev            uint64   `json:"dev"`
	AvailableBytes uint64   `json:"available_bytes"`
	BytesPerSecond float64  `json:"bytes_per_second"`
	SecondsToFull  *float64 `json:"seconds_to_full,omitempty"`
}

// Grown counts the files that grew; the others were written without growing.
func (t Top) Grown() int {
	n := 0
	for _, f := range t.Files {
		if f.Grew > 0 {
			n++
		}
	}
	return n
}

type TopOptions struct {
	// Duration of the watch; 0 watches until ctx ends.
	Duration time.Duration
	// OneFilesystem leaves out the filesystems mounted below the path.
	OneFilesystem bool
	// Started is told which mount points are being watched.
	Started func(watched []string)
}

// BuildTop watches the filesystem holding path, and unless told otherwise
// those mounted below it, for the files that grow, and advises how to stop
// the writers of the one that grows most.
func BuildTop(ctx context.Context, path string, opts TopOptions) (Top, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Top{}, err
	}
	ms, err := mounts.Under(abs)
	if err != nil {
		// Without mountinfo, the path's own filesystem can still be watched.
		ms = mounts.Result{Holding: mounts.Mount{Point: abs}}
	}
	if opts.OneFilesystem {
		ms.Below = nil
	}
	paths := []string{abs}
	for _, m := range ms.Below {
		paths = append(paths, m.Point)
	}
	res, err := watch.Filesystem(ctx, paths, opts.Duration, opts.Started)
	if err != nil {
		return Top{}, err
	}

	t := Top{Path: abs, Dev: res.Dev, Seconds: res.Seconds, Interrupted: ctx.Err() != nil, Files: res.Files,
		AvailableBytes: res.AvailableBytes, Skipped: res.Skipped, Advice: []advise.Advice{}, Overflowed: res.Overflowed}
	t.Filesystems = topFilesystems(res, ms)
	t.BytesPerSecond, t.SecondsToFull = t.Filesystems[0].BytesPerSecond, t.Filesystems[0].SecondsToFull
	if t.Grown() > 0 {
		var writers []advise.Writer
		for _, wr := range res.Files[0].Writers {
			_, err := proc.ReadStatus(wr.Process.PID)
			writers = append(writers, advise.Writer{Process: wr.Process, Origin: wr.Origin, Exited: err != nil,
				Files: []string{res.Files[0].Path}})
		}
		t.Advice = advise.For(writers)
		if f := res.Files[0]; !f.Deleted {
			if a, ok := advise.Unrotated(f.Path); ok {
				t.Logrotate = &a
			}
		}
	}
	return t, nil
}

// topFilesystems adds up the growth of each filesystem watched. A file is
// counted on the filesystem with its device number or, failing that, the
// deepest mount point above its path. The first one watched is the one
// holding the path, which gets whatever matches no other.
func topFilesystems(res watch.FilesystemResult, ms mounts.Result) []TopFilesystem {
	byPath := map[string]mounts.Mount{ms.Holding.Point: ms.Holding}
	for _, m := range ms.Below {
		byPath[m.Point] = m
	}
	fss := make([]TopFilesystem, len(res.Watched))
	for i, w := range res.Watched {
		m := byPath[w.Path]
		if i == 0 {
			m = ms.Holding
		}
		fss[i] = TopFilesystem{MountPoint: cmp.Or(m.Point, w.Path), FSType: m.FSType, Dev: w.Dev, AvailableBytes: w.AvailableBytes}
	}
	for _, f := range res.Files {
		fss[filesystemOf(fss, f)].BytesPerSecond += f.BytesPerSecond
	}
	for i := range fss {
		if fss[i].BytesPerSecond > 0 {
			fss[i].SecondsToFull = new(float64(fss[i].AvailableBytes) / fss[i].BytesPerSecond)
		}
	}
	return fss
}

func filesystemOf(fss []TopFilesystem, f watch.GrownFile) int {
	if i := slices.IndexFunc(fss, func(fs TopFilesystem) bool { return fs.Dev == f.Dev }); i >= 0 {
		return i
	}
	deepest, depth := 0, -1
	for i, fs := range fss {
		if isUnder(f.Path, fs.MountPoint) && len(fs.MountPoint) > depth {
			deepest, depth = i, len(fs.MountPoint)
		}
	}
	return deepest
}
