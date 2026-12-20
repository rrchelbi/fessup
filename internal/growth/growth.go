// Package growth samples how fast a file grows and how long the free space on
// its filesystem will last at that rate.
package growth

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/rrchelbi/fessup/internal/proc"
	"golang.org/x/sys/unix"
)

type Descriptor struct {
	PID int `json:"pid"`
	FD  int `json:"fd"`
}

type Result struct {
	Seconds        float64 `json:"seconds"`
	StartSize      int64   `json:"start_size"`
	EndSize        int64   `json:"end_size"`
	BytesPerSecond float64 `json:"bytes_per_second"`
	// Truncated means the file shrank while sampled, as logrotate's
	// copytruncate does. The rate then counts only the growth.
	Truncated      bool     `json:"truncated"`
	AvailableBytes uint64   `json:"available_bytes"`
	SecondsToFull  *float64 `json:"seconds_to_full,omitempty"`
	// Interrupted means sampling was cut short, so the rate rests on fewer
	// samples than asked for.
	Interrupted bool `json:"interrupted,omitempty"`
	// ActiveWriters are the descriptors whose offset moved, which tells
	// apart the processes actually writing from those holding the file open.
	ActiveWriters []Descriptor `json:"active_writers"`
}

func (r Result) IsActive(pid, fd int) bool {
	for _, d := range r.ActiveWriters {
		if d.PID == pid && d.FD == fd {
			return true
		}
	}
	return false
}

type sample struct {
	at   time.Time
	size int64
}

// Measure samples the file through an O_PATH descriptor, which needs no read
// permission and keeps following the same inode if the file is renamed or
// deleted meanwhile. Cancelling ctx ends sampling early with what was measured.
func Measure(ctx context.Context, path string, duration, interval time.Duration, writers []Descriptor) (Result, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return Result{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)

	startPos := offsets(writers)
	var samples []sample
	interrupted := false
	deadline := time.Now().Add(duration)
	for {
		size, err := sizeOf(fd)
		if err != nil {
			return Result{}, err
		}
		now := time.Now()
		samples = append(samples, sample{now, size})
		if interrupted || !now.Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			interrupted = true
		case <-time.After(min(interval, deadline.Sub(now))):
		}
	}

	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return Result{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	r := summarize(samples, available(fs))
	r.Interrupted = interrupted
	r.ActiveWriters = moved(startPos, offsets(writers))
	return r, nil
}

func sizeOf(fd int) (int64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, fmt.Errorf("fstat: %w", err)
	}
	return st.Size, nil
}

func summarize(samples []sample, available uint64) Result {
	first, last := samples[0], samples[len(samples)-1]
	r := Result{
		Seconds:        last.at.Sub(first.at).Seconds(),
		StartSize:      first.size,
		EndSize:        last.size,
		AvailableBytes: available,
	}
	var grown int64
	for i := 1; i < len(samples); i++ {
		if delta := samples[i].size - samples[i-1].size; delta >= 0 {
			grown += delta
		} else {
			r.Truncated = true
		}
	}
	if r.Seconds > 0 {
		r.BytesPerSecond = float64(grown) / r.Seconds
	}
	if r.BytesPerSecond > 0 {
		toFull := float64(available) / r.BytesPerSecond
		r.SecondsToFull = &toFull
	}
	return r
}

func offsets(ds []Descriptor) map[Descriptor]int64 {
	pos := make(map[Descriptor]int64, len(ds))
	for _, d := range ds {
		if info, err := proc.ReadFDInfo(d.PID, d.FD); err == nil {
			pos[d] = info.Pos
		}
	}
	return pos
}

// An O_APPEND descriptor's offset moves only on its own writes, never on
// another process's, so a moved offset reliably marks an active writer.
func moved(before, after map[Descriptor]int64) []Descriptor {
	active := []Descriptor{}
	for d, start := range before {
		if end, ok := after[d]; ok && end != start {
			active = append(active, d)
		}
	}
	slices.SortFunc(active, func(a, b Descriptor) int { return cmp.Or(a.PID-b.PID, a.FD-b.FD) })
	return active
}

// Between measures a file that no process holds open, from its size when it
// was first seen and its size now. Without a descriptor it can only be looked
// up by name, so a file rotated meanwhile (another inode under the same name)
// is an error.
func Between(path string, ino uint64, startSize int64, since time.Time) (Result, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return Result{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Ino != ino {
		return Result{}, fmt.Errorf("%s was replaced while sampled", path)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return Result{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	r := summarize([]sample{{since, startSize}, {time.Now(), st.Size}}, available(fs))
	r.ActiveWriters = []Descriptor{}
	return r, nil
}

func available(fs unix.Statfs_t) uint64 {
	blockSize := uint64(fs.Frsize)
	if blockSize == 0 {
		blockSize = uint64(fs.Bsize)
	}
	return fs.Bavail * blockSize
}
