package report

import (
	"context"
	"path/filepath"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/proc"
	"github.com/rrchelbi/fessup/internal/watch"
)

type Top struct {
	Path        string            `json:"path"`
	Dev         uint64            `json:"dev"`
	Seconds     float64           `json:"seconds"`
	Interrupted bool              `json:"interrupted"`
	Files       []watch.GrownFile `json:"files"`
	// BytesPerSecond is how fast all the files grew together.
	BytesPerSecond float64  `json:"bytes_per_second"`
	AvailableBytes uint64   `json:"available_bytes"`
	SecondsToFull  *float64 `json:"seconds_to_full,omitempty"`
	// Advice is for the writers of the file that grew most.
	Advice []advise.Advice `json:"advice"`
	// Logrotate adds the logrotate entry the file that grew most has none of.
	Logrotate  *advise.Advice `json:"logrotate,omitempty"`
	Overflowed bool           `json:"overflowed"`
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

// BuildTop watches the whole filesystem holding path for the files that
// grow, and advises how to stop the writers of the one that grows most.
func BuildTop(ctx context.Context, path string, duration time.Duration, started func()) (Top, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Top{}, err
	}
	res, err := watch.Filesystem(ctx, abs, duration, started)
	if err != nil {
		return Top{}, err
	}

	t := Top{Path: abs, Dev: res.Dev, Seconds: res.Seconds, Interrupted: ctx.Err() != nil, Files: res.Files,
		AvailableBytes: res.AvailableBytes, Advice: []advise.Advice{}, Overflowed: res.Overflowed}
	for _, f := range res.Files {
		t.BytesPerSecond += f.BytesPerSecond
	}
	if t.BytesPerSecond > 0 {
		t.SecondsToFull = new(float64(t.AvailableBytes) / t.BytesPerSecond)
	}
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
