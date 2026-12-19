// Package output renders reports as text or JSON.
package output

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/rrchelbi/fessup/internal/advise"
	"github.com/rrchelbi/fessup/internal/growth"
	"github.com/rrchelbi/fessup/internal/report"
	"github.com/rrchelbi/fessup/internal/scan"
)

func JSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func Text(w io.Writer, r report.Report) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	t := r.Target
	if t.Deleted {
		fmt.Fprintf(tw, "%s (deleted, %s on disk, device %d:%d, inode %d)\n",
			controlEscaper.Replace(t.Path), humanBytes(float64(t.DiskUsage)), major(t.Dev), minor(t.Dev), t.Ino)
	} else {
		fmt.Fprintf(tw, "%s (device %d:%d, inode %d)\n", t.Path, major(t.Dev), minor(t.Dev), t.Ino)
	}
	if rot := r.Rotation; rot != nil {
		fmt.Fprintf(tw, "Rotated: %s is another file now, but the writers below still write to this one.\n",
			controlEscaper.Replace(rot.Name))
	}
	if len(r.Entries) == 0 {
		fmt.Fprintln(tw, "No process has it open.")
	} else {
		writeTable(tw, r)
	}
	if g := r.Growth; g != nil {
		fmt.Fprintln(tw)
		writeGrowth(tw, *g)
		if len(r.Entries) == 0 && g.BytesPerSecond > 0 {
			fmt.Fprintln(tw, "It grew while no process held it open, so its writer opens and closes it on each write.")
		}
	}
	if rot := r.Rotation; rot != nil && len(rot.Reopen) > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintf(tw, "To make them write to %s instead (fessup has not run any of these):\n", controlEscaper.Replace(rot.Name))
		for _, a := range rot.Reopen {
			writeAdvice(tw, a)
		}
	} else if len(r.Advice) > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintln(tw, "To stop it (fessup has not run any of these):")
		for _, a := range r.Advice {
			writeAdvice(tw, a)
		}
	}
	if rc := r.Reclaim; rc != nil {
		fmt.Fprintln(tw)
		indent := ""
		if len(rc.Commands) > 0 {
			fmt.Fprintln(tw, "Or, to free its space now without stopping anything (fessup has not run this either):")
			indent = "    "
		}
		for _, c := range rc.Commands {
			fmt.Fprintf(tw, "\n    $ %s\n", c)
		}
		for _, n := range rc.Notes {
			fmt.Fprintf(tw, "%s%s\n", indent, n)
		}
	}
	writeLogrotate(tw, r.Logrotate, "it")
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(r.RotatedAway) > 0 {
		fmt.Fprintf(w, "\nIt was rotated, but processes still write to the file that had its name before:\n")
		return textFiles(w, r.RotatedAway)
	}
	return nil
}

func TextDeleted(w io.Writer, d report.Deleted) error {
	switch len(d.Files) {
	case 0:
		_, err := fmt.Fprintln(w, "No deleted file is held open.")
		return err
	case 1:
		fmt.Fprintf(w, "1 deleted file is still held open, using %s.\n", humanBytes(float64(d.DiskUsage)))
	default:
		fmt.Fprintf(w, "%d deleted files are still held open, using %s.\n", len(d.Files), humanBytes(float64(d.DiskUsage)))
	}
	return textFiles(w, d.Files)
}

func TextDirectory(w io.Writer, d report.Directory) error {
	held := 0
	for _, r := range d.Files {
		if len(r.Entries) > 0 {
			held++
		}
	}
	grownUnheld := len(d.Files) - held
	switch {
	case len(d.Files) == 0:
		fmt.Fprintf(w, "No file under %s is held open", d.Path)
		if d.Unreadable == 0 {
			fmt.Fprintln(w, ".")
		} else {
			fmt.Fprintln(w, " in the parts fessup could read.")
		}
	case grownUnheld == 0:
		fmt.Fprintf(w, "%s under %s held open, fastest growing first.\n", files(held), d.Path)
	default:
		them := "them"
		if grownUnheld == 1 {
			them = "it"
		}
		fmt.Fprintf(w, "%s under %s held open, and %s grew with no process holding %s. Fastest growing first.\n",
			files(held), d.Path, files(grownUnheld), them)
	}
	if d.Unreadable > 0 {
		fmt.Fprintf(w, "%d subdirectories could not be read; run as root to see their files.\n", d.Unreadable)
	}
	return textFiles(w, d.Files)
}

func files(n int) string {
	if n == 1 {
		return "1 file"
	}
	return strconv.Itoa(n) + " files"
}

func textFiles(w io.Writer, files []report.Report) error {
	for _, r := range files {
		fmt.Fprint(w, "\n────────\n\n")
		if err := Text(w, r); err != nil {
			return err
		}
	}
	return nil
}

func writeTable(w io.Writer, r report.Report) {
	fmt.Fprintln(w)
	if r.Growth != nil {
		fmt.Fprintln(w, "PID\tPPID\tUSER\tFD\tMODE\tWRITING\tORIGIN\tCOMMAND")
	} else {
		fmt.Fprintln(w, "PID\tPPID\tUSER\tFD\tMODE\tORIGIN\tCOMMAND")
	}
	for _, e := range r.Entries {
		p := e.Process
		for _, h := range e.Handles {
			mode := string(h.Mode)
			if h.Append {
				mode += " (append)"
			}
			fmt.Fprintf(w, "%d\t%d\t%s\t%d\t%s\t", p.PID, p.PPID, p.User, h.FD, mode)
			if r.Growth != nil {
				fmt.Fprintf(w, "%s\t", writing(*r.Growth, p.PID, h))
			}
			fmt.Fprintf(w, "%s\t%s\n", e.Origin, controlEscaper.Replace(p.Command()))
		}
		if m := e.Mapped; m != nil {
			mode, writes := "r", "-"
			if m.Writable {
				// Writes through a mapping move no offset, so sampling cannot tell.
				mode, writes = "rw (shared)", "?"
			}
			fmt.Fprintf(w, "%d\t%d\t%s\tmem\t%s\t", p.PID, p.PPID, p.User, mode)
			if r.Growth != nil {
				fmt.Fprintf(w, "%s\t", writes)
			}
			fmt.Fprintf(w, "%s\t%s\n", e.Origin, controlEscaper.Replace(p.Command()))
		}
	}
}

// A newline or tab inside a command line would break the table.
var controlEscaper = strings.NewReplacer("\n", `\n`, "\t", `\t`, "\r", `\r`)

func writing(g growth.Result, pid int, h scan.Handle) string {
	switch {
	case !h.Mode.Writes():
		return "-"
	case g.IsActive(pid, h.FD):
		return "yes"
	}
	return "idle"
}

func writeGrowth(w io.Writer, g growth.Result) {
	over := fmt.Sprintf("over %.1fs", g.Seconds)
	if g.Interrupted {
		over += " (interrupted)"
	}
	if g.BytesPerSecond > 0 {
		fmt.Fprintf(w, "Growth:\t+%s/s %s (%s → %s)", humanBytes(g.BytesPerSecond), over,
			humanBytes(float64(g.StartSize)), humanBytes(float64(g.EndSize)))
	} else {
		fmt.Fprintf(w, "Growth:\tnone %s (%s)", over, humanBytes(float64(g.EndSize)))
	}
	if g.Truncated {
		fmt.Fprint(w, ", truncated while sampled")
	}
	fmt.Fprintln(w)

	fmt.Fprintf(w, "Disk:\t%s available", humanBytes(float64(g.AvailableBytes)))
	if g.SecondsToFull != nil {
		fmt.Fprintf(w, ", full in %s at this rate", approx(*g.SecondsToFull))
	}
	fmt.Fprintln(w)
}

func writeAdvice(w io.Writer, a advise.Advice) {
	pids := make([]string, len(a.PIDs))
	for i, pid := range a.PIDs {
		pids[i] = strconv.Itoa(pid)
	}
	switch len(pids) {
	case 0:
		fmt.Fprintf(w, "\n  %s\n", a.Origin)
	case 1:
		fmt.Fprintf(w, "\n  %s, PID %s\n", a.Origin, pids[0])
	default:
		fmt.Fprintf(w, "\n  %s, PIDs %s\n", a.Origin, strings.Join(pids, " "))
	}
	for _, c := range a.Commands {
		fmt.Fprintf(w, "    $ %s\n", c)
	}
	for _, n := range a.Notes {
		fmt.Fprintf(w, "    %s\n", controlEscaper.Replace(n))
	}
}

// writeLogrotate names the log as subject.
func writeLogrotate(w io.Writer, a *advise.Advice, subject string) {
	if a == nil {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Nothing rotates %s. To add a logrotate entry for it (fessup has not run these):\n", subject)
	writeAdvice(w, *a)
}

func humanBytes(n float64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%.0f B", n)
	}
	exp := 0
	for n >= unit*unit && exp < 4 {
		n /= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", n/unit, "KMGTP"[exp])
}

func approx(seconds float64) string {
	switch {
	case seconds >= 48*3600:
		return fmt.Sprintf("about %.0f days", seconds/86400)
	case seconds >= 3600:
		d := time.Duration(seconds) * time.Second
		return fmt.Sprintf("about %dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	case seconds >= 60:
		return fmt.Sprintf("about %d minutes", int(seconds/60))
	}
	return "under a minute"
}

// Same bit layout as glibc's gnu_dev_major and gnu_dev_minor.
func major(dev uint64) uint64 { return (dev>>8)&0xfff | (dev>>32)&^0xfff }
func minor(dev uint64) uint64 { return dev&0xff | (dev>>12)&^0xff }
