package output

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/rrchelbi/fessup/internal/report"
	"github.com/rrchelbi/fessup/internal/watch"
)

const (
	topShown          = 15
	topWritersPerFile = 3
)

func TextTop(w io.Writer, t report.Top) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	over := fmt.Sprintf("%.1fs", t.Seconds)
	if t.Interrupted {
		over += " (interrupted)"
	}
	fmt.Fprintf(tw, "Watched the filesystem holding %s (device %d:%d) for %s.\n", t.Path, major(t.Dev), minor(t.Dev), over)
	grown := t.Grown()
	switch grown {
	case 0:
		fmt.Fprintln(tw, "No file grew.")
	case 1:
		fmt.Fprintln(tw, "1 file grew.")
	default:
		fmt.Fprintf(tw, "%d files grew, fastest first.\n", grown)
	}
	if still := len(t.Files) - grown; still > 0 {
		fmt.Fprintf(tw, "%s written without growing.\n", wereWritten(still))
	}
	if t.Overflowed {
		fmt.Fprintln(tw, "The kernel dropped events, so some files may be missing.")
	}

	if grown > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintln(tw, "RATE\tGREW\tSIZE\tWRITERS\tFILE")
		for _, f := range t.Files[:min(grown, topShown)] {
			name := controlEscaper.Replace(f.Path)
			if f.Deleted {
				name += " (deleted)"
			}
			fmt.Fprintf(tw, "%s/s\t%s\t%s\t%s\t%s\n", humanBytes(f.BytesPerSecond), humanBytes(float64(f.Grew)),
				humanBytes(float64(f.Size)), writerList(f), name)
		}
		if grown > topShown {
			fmt.Fprintf(tw, "and %d more.\n", grown-topShown)
		}
		fmt.Fprintln(tw)
		fmt.Fprintf(tw, "Disk:\t%s available", humanBytes(float64(t.AvailableBytes)))
		if t.SecondsToFull != nil {
			fmt.Fprintf(tw, ", full in %s at %s/s, all these files together", approx(*t.SecondsToFull), humanBytes(t.BytesPerSecond))
		}
		fmt.Fprintln(tw)
	}

	if len(t.Advice) > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintf(tw, "To stop the writers of %s (fessup has not run any of these):\n", controlEscaper.Replace(t.Files[0].Path))
		for _, a := range t.Advice {
			writeAdvice(tw, a)
		}
	}
	if len(t.Files) > 0 {
		writeLogrotate(tw, t.Logrotate, controlEscaper.Replace(t.Files[0].Path))
	}
	if grown > 0 {
		fmt.Fprintln(tw)
		fmt.Fprintln(tw, "For the whole story of one file: fessup -w <file>, or sudo fessup --watch <file> for writers that come and go.")
	}
	return tw.Flush()
}

func wereWritten(n int) string {
	if n == 1 {
		return "1 more file was"
	}
	return strconv.Itoa(n) + " more files were"
}

func writerList(f watch.GrownFile) string {
	var parts []string
	for _, wr := range f.Writers[:min(len(f.Writers), topWritersPerFile)] {
		parts = append(parts, fmt.Sprintf("%d %s", wr.Process.PID, controlEscaper.Replace(wr.Process.Comm)))
	}
	if more := len(f.Writers) - topWritersPerFile; more > 0 {
		parts = append(parts, fmt.Sprintf("+%d", more))
	}
	if f.Unidentified > 0 {
		parts = append(parts, fmt.Sprintf("%d gone", f.Unidentified))
	}
	return strings.Join(parts, ", ")
}
