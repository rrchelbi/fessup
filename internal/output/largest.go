package output

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/rrchelbi/fessup/internal/report"
)

const largestHoldersPerFile = 3

func TextLargest(w io.Writer, l report.Largest) error {
	return textLargest(w, l, time.Now())
}

func textLargest(w io.Writer, l report.Largest, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	also := ""
	if len(l.Filesystems) > 1 {
		var points []string
		for _, fs := range l.Filesystems[1:] {
			points = append(points, controlEscaper.Replace(fs.MountPoint))
		}
		also = ", including the filesystems mounted at " + strings.Join(points, ", ")
	}
	fmt.Fprintf(tw, "Looked through %s using %s under %s%s.\n",
		filesCount(l.Scanned), humanBytes(float64(l.ScannedBytes)), controlEscaper.Replace(l.Path), also)
	if l.Unreadable > 0 {
		fmt.Fprintf(tw, "%d directories could not be read; run as root to see their files.\n", l.Unreadable)
	}

	if len(l.Files) > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintln(tw, "USED\tMODIFIED\tHELD BY\tFILE")
		for _, f := range l.Files {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", humanBytes(float64(f.DiskUsage)), ago(now, f.Modified),
				holderList(f), controlEscaper.Replace(f.Path))
		}
	}
	if len(l.Directories) > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintln(tw, "USED\tFILES\tDIRECTORY (the files directly in it)")
		for _, d := range l.Directories {
			fmt.Fprintf(tw, "%s\t%d\t%s\n", humanBytes(float64(d.DiskUsage)), d.Files, controlEscaper.Replace(d.Path))
		}
	}

	if len(l.Filesystems) > 0 {
		fmt.Fprintln(tw)
		label := "Disk:"
		for _, fs := range l.Filesystems {
			fmt.Fprintf(tw, "%s\t%s\t%s available of %s\n", label, controlEscaper.Replace(fs.MountPoint),
				humanBytes(float64(fs.AvailableBytes)), humanBytes(float64(fs.SizeBytes)))
			label = ""
		}
	}
	if l.DeletedHeld > 0 {
		use := "use"
		if l.DeletedHeld == 1 {
			use = "uses"
		}
		fmt.Fprintf(tw, "\n%s deleted but still held open %s %s more, which no walk can find: fessup --deleted %s lists them.\n",
			filesCount(l.DeletedHeld), use, humanBytes(float64(l.DeletedHeldBytes)), controlEscaper.Replace(l.Path))
	}

	if len(l.Advice) > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintf(tw, "To stop the writers of %s (fessup has not run any of these):\n", controlEscaper.Replace(l.AdviceFor))
		for _, a := range l.Advice {
			writeAdvice(tw, a)
		}
	}
	writeLogrotate(tw, l.Logrotate, controlEscaper.Replace(l.LogrotateFor))
	return tw.Flush()
}

func filesCount(n int) string {
	if n == 1 {
		return "1 file"
	}
	return formatCount(n) + " files"
}

// formatCount groups thousands, as 412,331.
func formatCount(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// holderList names who holds the file, a w marking those writing to it.
func holderList(f report.LargestFile) string {
	var parts []string
	for _, e := range f.Holders[:min(len(f.Holders), largestHoldersPerFile)] {
		mark := ""
		if e.Writes() {
			mark = " (w)"
		}
		parts = append(parts, fmt.Sprintf("%d %s%s", e.Process.PID, controlEscaper.Replace(e.Process.Comm), mark))
	}
	if more := len(f.Holders) - largestHoldersPerFile; more > 0 {
		parts = append(parts, fmt.Sprintf("+%d", more))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute") + " ago"
	case d < 48*time.Hour:
		return plural(int(d/time.Hour), "hour") + " ago"
	case d < 60*24*time.Hour:
		return plural(int(d/(24*time.Hour)), "day") + " ago"
	}
	return t.Format("2006-01-02")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}
