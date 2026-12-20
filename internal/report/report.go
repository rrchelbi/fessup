// Package report runs the whole investigation of a file: who has it open,
// what started them, how fast it grows and how to stop the writers.
package report

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/growth"
	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/proc"
	"github.com/rrchelbi/fessup/internal/scan"
)

type Entry struct {
	scan.Match
	Origin origin.Origin `json:"origin"`
}

type Report struct {
	Target  scan.Target     `json:"target"`
	Entries []Entry         `json:"matches"`
	Denied  int             `json:"denied"`
	Growth  *growth.Result  `json:"growth,omitempty"`
	Advice  []advise.Advice `json:"advice"`
	// Reclaim frees a deleted file's space without stopping its holders.
	Reclaim  *advise.Advice `json:"reclaim,omitempty"`
	Rotation *Rotation      `json:"rotation,omitempty"`
	// RotatedAway are the files that used to have this one's name, rotated
	// away while processes still write to them. They are only looked for
	// when nothing writes to this one.
	RotatedAway []Report `json:"rotated_away,omitempty"`
	// Logrotate adds the logrotate entry a growing log has none of.
	Logrotate *advise.Advice `json:"logrotate,omitempty"`
}

// suggestLogrotate is only for a log seen growing: one that grows nowhere
// near the disk's limits is not worth a new logrotate entry, and a rotated
// one already has one.
func (r *Report) suggestLogrotate() {
	if r.Growth == nil || r.Growth.BytesPerSecond <= 0 || r.Rotation != nil || r.Target.Deleted {
		return
	}
	if a, ok := advise.Unrotated(r.Target.Path); ok {
		r.Logrotate = &a
	}
}

// Rotation means the file was renamed or deleted, and another file now has
// its name, but processes still write to it rather than to that other file.
type Rotation struct {
	// Name is the one its writers opened it by.
	Name string `json:"name"`
	// Reopen makes the writers switch to the file now at Name.
	Reopen []advise.Advice `json:"reopen"`
}

type Deleted struct {
	Files     []Report `json:"files"`
	DiskUsage int64    `json:"disk_usage"`
	Denied    int      `json:"denied"`
}

type Options struct {
	WritersOnly bool
	// Sample is how long to watch the file grow; 0 skips it.
	Sample time.Duration
}

const sampleInterval = 250 * time.Millisecond

// DirectoryError tells the caller to use BuildDirectory instead.
type DirectoryError struct{ Path string }

func (e DirectoryError) Error() string { return e.Path + " is a directory" }

// Build fails only when the file cannot be examined at all. Processes that
// exit during the investigation are left out.
func Build(ctx context.Context, path string, opts Options) (Report, error) {
	if fi, err := os.Stat(path); err != nil {
		return Report{}, err
	} else if fi.IsDir() {
		return Report{}, DirectoryError{path}
	}

	res, err := scan.Scan(path, scan.Options{WritersOnly: opts.WritersOnly})
	if err != nil {
		return Report{}, err
	}
	r, writers := assemble(res)
	var awayJobs []sampleJob
	if !slices.ContainsFunc(r.Entries, func(e Entry) bool { return e.Writes() }) {
		r.RotatedAway, awayJobs = rotatedAway(res.Target)
	}
	if opts.Sample > 0 {
		var wg sync.WaitGroup
		wg.Go(func() { sampleAll(ctx, r.RotatedAway, awayJobs, opts.Sample) })
		g, err := growth.Measure(ctx, res.Target.Path, opts.Sample, sampleInterval, writers)
		wg.Wait()
		if err != nil {
			return Report{}, fmt.Errorf("measure growth: %w", err)
		}
		r.Growth = &g
		r.suggestLogrotate()
	}
	return r, nil
}

// rotatedAway looks for the files that had path's name and still have
// writers. A deleted one is sampled through its writer's descriptor.
func rotatedAway(t scan.Target) ([]Report, []sampleJob) {
	found, err := scan.RotatedAway(t)
	if err != nil {
		return nil, nil
	}
	var reports []Report
	var jobs []sampleJob
	for _, f := range found {
		r, writers := assemble(f)
		if len(r.Entries) == 0 {
			continue
		}
		r.Denied = 0
		path := f.Target.Path
		if f.Target.Deleted {
			holder, fd, ok := reclaimVia(r.Entries)
			if !ok {
				continue
			}
			path = proc.Path(holder.PID, "fd", strconv.Itoa(fd))
		}
		reports = append(reports, r)
		jobs = append(jobs, sampleJob{len(reports) - 1, path, writers})
	}
	return reports, jobs
}

// BuildDeleted reports every deleted file still held open, or with under set,
// those that used to be under that directory. All files are sampled at once.
func BuildDeleted(ctx context.Context, under string, opts Options) (Deleted, error) {
	res, err := scan.Deleted(scan.Options{WritersOnly: opts.WritersOnly})
	if err != nil {
		return Deleted{}, err
	}
	if under != "" {
		if under, err = filepath.Abs(under); err != nil {
			return Deleted{}, err
		}
	}

	d := Deleted{Files: []Report{}, Denied: res.Denied}
	var jobs []sampleJob
	for _, f := range res.Files {
		if under != "" && !isUnder(f.Target.Path, under) {
			continue
		}
		r, writers := assemble(f)
		if len(r.Entries) == 0 {
			continue
		}
		r.Denied = 0
		holder, fd, held := reclaimVia(r.Entries)
		if mappers := mappersOf(r.Entries); len(mappers) > 0 {
			r.Reclaim = new(advise.NoReclaim(mappers))
		} else if held {
			r.Reclaim = new(advise.Reclaim(holder, fd))
		}
		if held {
			jobs = append(jobs, sampleJob{len(d.Files), proc.Path(holder.PID, "fd", strconv.Itoa(fd)), writers})
		}
		d.Files = append(d.Files, r)
		d.DiskUsage += f.Target.DiskUsage
	}
	if opts.Sample > 0 {
		sampleAll(ctx, d.Files, jobs, opts.Sample)
	}
	return d, nil
}

func mappersOf(entries []Entry) []int {
	var pids []int
	for _, e := range entries {
		if e.Mapped != nil {
			pids = append(pids, e.Process.PID)
		}
	}
	return pids
}

type Directory struct {
	Path  string   `json:"path"`
	Files []Report `json:"files"`
	// Unreadable counts subdirectories that could not be listed.
	Unreadable int `json:"unreadable_dirs"`
	Denied     int `json:"denied"`
}

// BuildDirectory reports every file under dir that a process holds open and,
// when sampling, the others that grew anyway because their writer opens and
// closes them each time. Files growing fastest come first.
func BuildDirectory(ctx context.Context, dir string, opts Options) (Directory, error) {
	walkedAt := time.Now()
	res, err := scan.Directory(dir, scan.Options{WritersOnly: opts.WritersOnly})
	if err != nil {
		return Directory{}, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return Directory{}, err
	}

	d := Directory{Path: dir, Files: []Report{}, Unreadable: res.Unreadable, Denied: res.Denied}
	var jobs []sampleJob
	for _, f := range res.Held {
		r, writers := assemble(f)
		if len(r.Entries) == 0 {
			continue
		}
		r.Denied = 0
		d.Files = append(d.Files, r)
		jobs = append(jobs, sampleJob{len(d.Files) - 1, f.Target.Path, writers})
	}
	if opts.Sample == 0 {
		return d, nil
	}

	sampleAll(ctx, d.Files, jobs, opts.Sample)
	for _, t := range res.Unheld {
		g, err := growth.Between(t.Path, t.Ino, t.Size, walkedAt)
		if err != nil || g.BytesPerSecond <= 0 {
			continue
		}
		g.Interrupted = ctx.Err() != nil
		d.Files = append(d.Files, Report{Target: t, Entries: []Entry{}, Growth: &g, Advice: []advise.Advice{}})
	}
	for i := range d.Files {
		d.Files[i].suggestLogrotate()
	}
	slices.SortStableFunc(d.Files, func(a, b Report) int {
		return cmp.Or(cmp.Compare(rate(b), rate(a)), cmp.Compare(b.Target.DiskUsage, a.Target.DiskUsage))
	})
	return d, nil
}

func isDirectory(path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return fi.IsDir(), nil
}

func rate(r Report) float64 {
	if r.Growth == nil {
		return 0
	}
	return r.Growth.BytesPerSecond
}

type sampleJob struct {
	file    int
	path    string
	writers []growth.Descriptor
}

// sampleAll measures every file at once, so the whole run takes one sampling
// period. A file whose holders all exit meanwhile cannot be sampled; it is
// still reported, without growth.
func sampleAll(ctx context.Context, files []Report, jobs []sampleJob, period time.Duration) {
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(func() {
			if g, err := growth.Measure(ctx, job.path, period, sampleInterval, job.writers); err == nil {
				files[job.file].Growth = &g
			}
		})
	}
	wg.Wait()
}

func assemble(res scan.Result) (Report, []growth.Descriptor) {
	r := Report{Target: res.Target, Entries: []Entry{}, Denied: res.Denied}
	var descriptors []growth.Descriptor
	var writers []advise.Writer
	for _, m := range res.Matches {
		o, err := origin.Detect(m.Process.PID)
		if err != nil {
			continue
		}
		r.Entries = append(r.Entries, Entry{Match: m, Origin: o})
		for _, h := range m.Handles {
			if h.Mode.Writes() {
				descriptors = append(descriptors, growth.Descriptor{PID: m.Process.PID, FD: h.FD})
			}
		}
		if m.Writes() {
			writers = append(writers, advise.Writer{Process: m.Process, Origin: o, Files: []string{res.Target.Path}})
		}
	}
	r.Advice = advise.For(writers)
	if len(writers) > 0 {
		if name, ok := scan.RotatedFrom(res.Target); ok {
			r.Rotation = &Rotation{Name: name, Reopen: advise.Reopen(writers, name)}
		}
	}
	return r, descriptors
}

// reclaimVia prefers a writer's descriptor, which is also the one to sample.
// With only writers shown, the file may be left with no descriptor at all
// when its writers map it instead.
func reclaimVia(entries []Entry) (holder scan.Process, fd int, ok bool) {
	for _, e := range entries {
		for _, h := range e.Handles {
			if h.Mode.Writes() {
				return e.Process, h.FD, true
			}
		}
	}
	for _, e := range entries {
		if len(e.Handles) > 0 {
			return e.Process, e.Handles[0].FD, true
		}
	}
	return scan.Process{}, 0, false
}

func isUnder(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}
