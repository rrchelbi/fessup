package report

import (
	"context"
	"path/filepath"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/proc"
	"github.com/rrchelbi/fessup/internal/watch"
)

type WatchedWriter struct {
	watch.Writer
	Exited bool `json:"exited"`
}

type Watch struct {
	Path        string          `json:"path"`
	IsDir       bool            `json:"is_dir"`
	Seconds     float64         `json:"seconds"`
	Interrupted bool            `json:"interrupted"`
	Writers     []WatchedWriter `json:"writers"`
	Advice      []advise.Advice `json:"advice"`
	// Unidentified writers exited before fessup could see who they were.
	Unidentified      int                      `json:"unidentified"`
	UnidentifiedFiles []watch.UnidentifiedFile `json:"unidentified_files"`
	Overflowed        bool                     `json:"overflowed"`
}

// BuildWatch watches path for writers until ctx ends or for duration, if not
// 0, and advises how to stop them and what started those already gone.
func BuildWatch(ctx context.Context, path string, duration time.Duration, hooks watch.Hooks) (Watch, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Watch{}, err
	}
	isDir, err := isDirectory(abs)
	if err != nil {
		return Watch{}, err
	}
	res, err := watch.Watch(ctx, abs, duration, hooks)
	if err != nil {
		return Watch{}, err
	}

	w := Watch{Path: abs, IsDir: isDir, Seconds: res.Seconds, Interrupted: ctx.Err() != nil,
		Writers: []WatchedWriter{}, Unidentified: res.Unidentified, UnidentifiedFiles: res.UnidentifiedFiles,
		Overflowed: res.Overflowed}
	var writers []advise.Writer
	for _, wr := range res.Writers {
		_, err := proc.ReadStatus(wr.Process.PID)
		exited := err != nil
		w.Writers = append(w.Writers, WatchedWriter{Writer: wr, Exited: exited})
		writers = append(writers, advise.Writer{Process: wr.Process, Origin: wr.Origin, Exited: exited, Files: wr.Files})
	}
	w.Advice = advise.For(writers)
	return w, nil
}
