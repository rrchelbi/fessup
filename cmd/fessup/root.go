package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/rrchelbi/fessup/internal/output"
	"github.com/rrchelbi/fessup/internal/report"
	"github.com/rrchelbi/fessup/internal/version"
	"github.com/rrchelbi/fessup/internal/watch"
	"github.com/spf13/cobra"
)

type ExitCode int

// Like grep's, the exit status tells scripts whether anything was found.
const (
	ExitFound    ExitCode = 0
	ExitNotFound ExitCode = 1
	ExitError    ExitCode = 2
)

var errNothingOpen = errors.New("no process has the file open")

type UsageError struct{ err error }

func (e UsageError) Error() string { return e.err.Error() }
func (e UsageError) Unwrap() error { return e.err }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) ExitCode {
	cmd := rootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)

	err := cmd.ExecuteContext(ctx)
	switch {
	case err == nil:
		return ExitFound
	case errors.Is(err, errNothingOpen):
		return ExitNotFound
	}
	fmt.Fprintf(stderr, "fessup: %v\n", err)
	if _, ok := errors.AsType[UsageError](err); ok {
		fmt.Fprintln(stderr, "Run 'fessup --help' for usage.")
	}
	return ExitError
}

var completionShells = []string{"bash", "zsh", "fish"}

// fessup takes a path and nothing else: subcommands such as "version" would
// shadow files of the same name, so everything else is a flag.
func rootCmd() *cobra.Command {
	var (
		opts       report.Options
		asJSON     bool
		deleted    bool
		watching   bool
		top        bool
		oneFS      bool
		largest    bool
		count      int
		completion string
	)
	cmd := &cobra.Command{
		Use:   "fessup [flags] <file or dir>\n  fessup --deleted [flags] [dir]\n  fessup --watch [flags] <file or dir>\n  fessup --top [flags] [path]\n  fessup --largest [flags] [path]",
		Short: "Find which processes are writing to a file, and how to stop them",
		Long: `fessup lists the processes that hold a file open, with their user,
command line and origin: a systemd service, a container, a cron job, an SSH
login or a manual run. Use -w to keep only those writing to it.

It then watches the file for a few seconds (--sample) to measure how fast it
grows, which writers are active, and when the disk will be full at that rate.
Ctrl-C ends the sampling early and still prints the report.

Given a directory, it does the same for every file under it that a process
holds open, plus any that grew while no process held them, fastest growing
first.

Finally it suggests how to stop each writer: systemctl for a service,
docker for a container, the crontab line for a cron job, kill otherwise.
It only prints these commands and never runs them.

A log rotated away while its writers still write to it, as app.log.1 is
when logrotate renamed it but the writer never reopened app.log, is flagged
as rotated. The advice is then how to make the writers reopen the log:
systemctl reload, kill -HUP, or a restart. Asked about the new, empty log,
fessup points to the old one.

With --deleted, it lists instead the deleted files that processes still hold
open, largest first. Their space is only freed when the last holder closes
them, which is why df can show a full disk that du cannot explain. Give a
directory to keep only the files that were under it.

With --watch, it instead reports each process as it writes to the file, or
to any file under the directory, until Ctrl-C or for --sample if given. This
catches writers that exit too quickly for a scan, such as a cron job running
date >> file, along with their origin. It needs root.

With --top, for when the disk is filling up and you don't know which file is
to blame, it watches the whole filesystem that holds path (/ by default),
and the disks mounted below path, for 10s, or for --sample if given. It lists
the files that grew, fastest first, with who wrote to them, when each
filesystem will be full, and how to stop the writers of the fastest.
-x keeps it to the filesystem holding path. It needs root.

With --largest, for a disk that is already full and no longer filling, it
walks the filesystem holding path (/ by default) and the disks mounted below
it, and lists the files and the directories using the most space, who holds
those files open, and the deleted files still held open. It advises how to
stop the writers of the largest file being written to, and suggests a
logrotate entry for the largest log nothing rotates. -n sets how many to
list, -x keeps it to one filesystem. Run it as root to see every directory.

Run it as root to see every user's processes.

Exit status: 0 if a process has the file open (with -w, open for writing),
for a directory if any file under it is held open or grew, and with --deleted
if a deleted file is held open, with --watch if anything wrote, and with
--top if a file grew, and with --largest if it found a file; 1 if not;
2 on an error or wrong usage.`,
		Example: `  fessup /var/log/syslog
  fessup -w --sample 10s app.log
  fessup --json --sample 0 app.log | jq '.advice'
  sudo fessup /var/log/nginx/access.log
  sudo fessup -w /var/log
  sudo fessup --deleted /var/log
  sudo fessup --watch --sample 2m /var/log/app.log
  sudo fessup --top
  sudo fessup --top --sample 1m /var
  sudo fessup --largest -n 30 /var`,

		Version: version.Get().String(),

		Args: func(cmd *cobra.Command, args []string) error {
			check := cobra.ExactArgs(1)
			switch {
			case completion != "":
				check = cobra.NoArgs
			case countTrue(deleted, watching, top, largest) > 1:
				return UsageError{errors.New("only one of --deleted, --watch, --top and --largest can be used at a time")}
			case oneFS && !top && !largest:
				return UsageError{errors.New("-x only applies to --top and --largest")}
			case cmd.Flags().Changed("count") && !largest:
				return UsageError{errors.New("-n only applies to --largest")}
			case count < 1:
				return UsageError{errors.New("-n must be at least 1")}
			case deleted, top, largest:
				check = cobra.MaximumNArgs(1)
			}
			if err := check(cmd, args); err != nil {
				return UsageError{err}
			}
			return nil
		},

		SilenceUsage:  true,
		SilenceErrors: true,

		RunE: func(cmd *cobra.Command, args []string) error {
			switch {
			case completion != "":
				return writeCompletion(cmd, completion)
			case deleted:
				var under string
				if len(args) == 1 {
					under = args[0]
				}
				return runDeleted(cmd, under, opts, asJSON)
			case watching:
				var limit time.Duration
				if cmd.Flags().Changed("sample") {
					limit = opts.Sample
				}
				return runWatch(cmd, args[0], limit, asJSON)
			case top:
				path := "/"
				if len(args) == 1 {
					path = args[0]
				}
				limit := defaultTopSample
				if cmd.Flags().Changed("sample") {
					limit = opts.Sample
				}
				return runTop(cmd, path, report.TopOptions{Duration: limit, OneFilesystem: oneFS}, asJSON)
			case largest:
				path := "/"
				if len(args) == 1 {
					path = args[0]
				}
				return runLargest(cmd, path, report.LargestOptions{Count: count, OneFilesystem: oneFS}, asJSON)
			}
			return runFile(cmd, args[0], opts, asJSON)
		},
	}

	cmd.SetVersionTemplate("{{.Version}}\n")
	cmd.CompletionOptions.DisableDefaultCmd = true

	flags := cmd.Flags()
	flags.BoolVarP(&opts.WritersOnly, "writers", "w", false, "only show descriptors open for writing")
	flags.BoolVar(&asJSON, "json", false, "print the result as JSON")
	flags.BoolVar(&deleted, "deleted", false, "list deleted files still held open, optionally only those under a directory")
	flags.BoolVar(&watching, "watch", false, "report processes as they write, until Ctrl-C or for --sample if given (needs root)")
	flags.BoolVar(&top, "top", false, "find the files growing fastest on the filesystem holding path, / by default (needs root)")
	flags.BoolVar(&largest, "largest", false, "list the files and directories using the most space under path, / by default")
	flags.IntVarP(&count, "count", "n", 15, "with --largest, how many files and directories to list")
	flags.BoolVarP(&oneFS, "one-file-system", "x", false, "with --top or --largest, leave out the filesystems mounted below path")
	flags.DurationVar(&opts.Sample, "sample", 3*time.Second, "how long to watch the file grow; 0 to skip")
	flags.StringVar(&completion, "completion", "", "print a completion script for `shell` (bash, zsh or fish)")
	flags.BoolP("version", "V", false, "print the version")
	_ = cmd.RegisterFlagCompletionFunc("completion", cobra.FixedCompletions(completionShells, cobra.ShellCompDirectiveNoFileComp))

	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return UsageError{err}
	})
	return cmd
}

func runFile(cmd *cobra.Command, path string, opts report.Options, asJSON bool) error {
	r, err := report.Build(cmd.Context(), path, opts)
	if _, isDir := errors.AsType[report.DirectoryError](err); isDir {
		return runDirectory(cmd, path, opts, asJSON)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w; if it was deleted while still open, fessup --deleted finds it", err)
	} else if err != nil {
		return err
	}
	if err := render(cmd, asJSON, r, func(w io.Writer) error { return output.Text(w, r) }); err != nil {
		return err
	}
	warnDenied(cmd, r.Denied)
	if len(r.Entries) == 0 {
		return errNothingOpen
	}
	return nil
}

func runDirectory(cmd *cobra.Command, dir string, opts report.Options, asJSON bool) error {
	d, err := report.BuildDirectory(cmd.Context(), dir, opts)
	if err != nil {
		return err
	}
	if err := render(cmd, asJSON, d, func(w io.Writer) error { return output.TextDirectory(w, d) }); err != nil {
		return err
	}
	warnDenied(cmd, d.Denied)
	if len(d.Files) == 0 {
		return errNothingOpen
	}
	return nil
}

func runDeleted(cmd *cobra.Command, under string, opts report.Options, asJSON bool) error {
	d, err := report.BuildDeleted(cmd.Context(), under, opts)
	if err != nil {
		return err
	}
	if err := render(cmd, asJSON, d, func(w io.Writer) error { return output.TextDeleted(w, d) }); err != nil {
		return err
	}
	warnDenied(cmd, d.Denied)
	if len(d.Files) == 0 {
		return errNothingOpen
	}
	return nil
}

func runWatch(cmd *cobra.Command, path string, limit time.Duration, asJSON bool) error {
	var hooks watch.Hooks
	if !asJSON {
		out := cmd.OutOrStdout()
		hooks.Started = func() {
			fmt.Fprintf(cmd.ErrOrStderr(), "fessup: watching %s for writers; Ctrl-C to stop\n", path)
		}
		hooks.Writer = func(wr watch.Writer) { _ = output.WatchedLine(out, wr) }
	}
	w, err := report.BuildWatch(cmd.Context(), path, limit, hooks)
	if errors.Is(err, watch.ErrNeedsRoot) {
		return errors.New("--watch needs root, because fanotify does; run it with sudo")
	} else if err != nil {
		return err
	}
	if !asJSON && len(w.Writers) > 0 {
		fmt.Fprintln(cmd.OutOrStdout())
	}
	if err := render(cmd, asJSON, w, func(out io.Writer) error { return output.TextWatch(out, w) }); err != nil {
		return err
	}
	if len(w.Writers) == 0 {
		return errNothingOpen
	}
	return nil
}

const defaultTopSample = 10 * time.Second

func runTop(cmd *cobra.Command, path string, opts report.TopOptions, asJSON bool) error {
	if !asJSON {
		opts.Started = func(watched []string) {
			howLong := "until Ctrl-C"
			if opts.Duration > 0 {
				howLong = "for " + opts.Duration.String() + "; Ctrl-C to stop early"
			}
			also := ""
			if len(watched) > 1 {
				also = " and those mounted at " + strings.Join(watched[1:], ", ")
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "fessup: watching the filesystem holding %s%s for growing files, %s\n", path, also, howLong)
		}
	}
	t, err := report.BuildTop(cmd.Context(), path, opts)
	if errors.Is(err, watch.ErrNeedsRoot) {
		return errors.New("--top needs root, because fanotify does; run it with sudo")
	} else if err != nil {
		return err
	}
	if err := render(cmd, asJSON, t, func(out io.Writer) error { return output.TextTop(out, t) }); err != nil {
		return err
	}
	if t.Grown() == 0 {
		return errNothingOpen
	}
	return nil
}

func runLargest(cmd *cobra.Command, path string, opts report.LargestOptions, asJSON bool) error {
	if !asJSON {
		fmt.Fprintf(cmd.ErrOrStderr(), "fessup: looking through %s for the largest files; Ctrl-C to stop\n", path)
	}
	l, err := report.BuildLargest(path, opts)
	if err != nil {
		return err
	}
	if err := render(cmd, asJSON, l, func(out io.Writer) error { return output.TextLargest(out, l) }); err != nil {
		return err
	}
	warnDenied(cmd, l.Denied)
	if len(l.Files) == 0 {
		return errNothingOpen
	}
	return nil
}

func countTrue(flags ...bool) int {
	n := 0
	for _, f := range flags {
		if f {
			n++
		}
	}
	return n
}

func render(cmd *cobra.Command, asJSON bool, v any, text func(io.Writer) error) error {
	if asJSON {
		return output.JSON(cmd.OutOrStdout(), v)
	}
	return text(cmd.OutOrStdout())
}

func warnDenied(cmd *cobra.Command, denied int) {
	if denied > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(),
			"fessup: warning: could not read the open files of %d processes; run as root to see them all\n",
			denied)
	}
}

func writeCompletion(cmd *cobra.Command, shell string) error {
	out := cmd.OutOrStdout()
	switch shell {
	case "bash":
		return cmd.GenBashCompletionV2(out, true)
	case "zsh":
		return cmd.GenZshCompletion(out)
	case "fish":
		return cmd.GenFishCompletion(out, true)
	}
	return UsageError{fmt.Errorf("--completion: unknown shell %q; use bash, zsh or fish", shell)}
}
