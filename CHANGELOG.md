# Changelog

Each release's section here becomes its GitHub release notes.

## [v0.4.0] - 2026-12-20

### Added

- Logs that a daemon writes for others are recognised, so fessup no longer
  suggests stopping that daemon, which would stop everything it serves:
  - A Docker container's log, written by dockerd: how to stop that container,
    a `truncate` that empties the log while it keeps running, and how to give
    a log with no `max-size` one, in the Compose file for a Compose service.
    Podman's `ctr.log`, written by conmon, gets the same.
  - A Kubernetes pod's log under `/var/log/pods`, written by containerd or
    CRI-O: the pod and container it belongs to, a `truncate`, and how to find
    the workload that owns the pod.
  - A systemd journal file: `journalctl --rotate --vacuum-size`, the
    `SystemMaxUse=` in force and how to lower it, and the services that
    logged most in the last minute, with how to stop the first.
- A log that grows while no logrotate entry covers it gets one to add: a
  ready-to-run command writing it to `/etc/logrotate.d`, without replacing a
  file already there, and `logrotate --debug` to check it. It appears for a
  single file, for each file of a directory, and with `--top` for the file
  that grew most.
- `fessup --largest [path]` lists the files and the directories using the
  most space under path, `/` by default, for a disk that is already full and
  no longer filling. It shows who holds those files open, the space the
  deleted files still held open take, how to stop the writers of the largest
  file being written to, and a logrotate entry for the largest log nothing
  rotates. `-n` sets how many to list; `-x` keeps it to one filesystem.

### Changed

- `--top` also watches the disks mounted below the path, such as a separate
  `/home` under `/`, and tmpfs outside `/dev` and `/run`, with a line for
  each filesystem that grew saying when it will be full. `-x`
  (`--one-file-system`) keeps it to the filesystem holding the path, as
  before. In the JSON, `filesystems` has each one, and `bytes_per_second`,
  `available_bytes` and `seconds_to_full` are now those of the filesystem
  holding the path.
- culprit is now called fessup. The command, the Go module
  (`github.com/rrchelbi/fessup`), the release binaries
  (`fessup-linux-amd64`, `fessup-linux-arm64`) and the `CULPRIT_*`
  environment variables of the test offenders (now `FESSUP_*`) all take the
  new name. Releases up to v0.3.0 keep the old one.

## [v0.3.0] - 2026-12-17

### Added

- `sudo culprit --top [path]` finds which files are filling the disk when you
  don't know where to look. It watches the whole filesystem holding path (`/`
  by default) for 10s, or for `--sample`, and lists the files that grew,
  fastest first, with their writers, how soon the disk will be full, and how
  to stop the writers of the fastest one.
- Rotated logs: a file renamed or deleted by log rotation that processes
  still write to, while another file has its name, is flagged as rotated.
  The advice then makes the writers reopen the log instead of stopping them:
  `systemctl reload`, `kill -HUP` for a process that handles SIGHUP, or a
  restart, plus the logrotate entry to add `copytruncate` to. Asked about the
  new, empty log, culprit points to the old file still being written.

## [v0.2.1] - 2026-12-15

### Fixed

- `--watch` could miss a short-lived writer that inherits the file already
  open, such as `date` in `date >> file`, and count it only as unidentified.
  It now also names the processes that opened the file during the watch,
  such as the shell that ran `date`, in the text output and in
  `unidentified_files` in the JSON.

## [v0.2.0] - 2026-12-15

### Added

- `culprit --deleted [dir]` lists deleted files that processes still hold
  open, the reason `df` reports a full disk that `du` cannot explain. Files
  come largest first, each with its holders, their origin, its growth and how
  to stop them, plus a `truncate -s 0 /proc/<pid>/fd/<n>` command that frees
  the space at once without stopping anything. A directory keeps only the
  files that were under it.
- A path that no longer exists now suggests `culprit --deleted`.
- `culprit <dir>` reports every file under a directory that a process holds
  open, with the same origin, growth and advice as for a single file, plus the
  files that grew while no process held them. Fastest growing first.
- Processes that map the file into memory are found too, as a `mem` row. A
  shared writable mapping counts as a writer, for `-w` and for the advice. A
  deleted file that is mapped gets a warning instead of the `truncate`
  command, which would crash its mappers.
- `culprit --watch <file or dir>` reports each process as it writes, using
  fanotify, until Ctrl-C or for `--sample`. It catches writers too short-lived
  for a scan, such as a cron job running `date >> file`, with their origin, and
  for those already gone names what started them. Needs root.
- The origin of a cron job keeps its command line, so its crontab line is
  found even after it exits.

## [v0.1.0] - 2026-12-14

First release. A file is filling up your disk: `culprit <file>` tells you who
is writing to it, what started them, how fast it grows and how to stop them.

### Who is writing

- Finds every process holding the file open by matching device and inode, so
  hard links, symlinks and bind mounts all count. Shows PID, parent, user,
  file descriptor, access mode and command line.
- `-w` keeps only descriptors open for writing.
- Warns when processes of other users could not be read without root.

### What started them

- Labels each writer as a systemd service or user service, a container
  (Docker, Podman or Kubernetes), a cron or `at` job, an SSH login, a manual
  run (noting tmux or screen), or unknown.
- Uses the cgroup, which survives reparenting, together with the parent chain.
  Jobs whose parent has exited are still traced back to their SSH login.

### How bad it is

- Watches the file for 3 seconds (`--sample`) and reports the growth rate,
  the space left on the filesystem and when it will be full at that rate.
- Shows which writers actually wrote during sampling and which only hold the
  file open.
- Notices a file that grows while no process holds it open, a sign of a
  writer that opens and closes it on each write.
- Ctrl-C ends sampling early and still prints the report.

### How to stop it

- Suggests one command per thing to stop: `systemctl stop` (with the timer
  that starts the service, and a warning about `Restart=`), `docker stop` or
  `docker compose stop` (with a warning about restart policies), the crontab
  line to remove and how to edit it, or `kill`. Adds `sudo` only when needed.
- Only prints the commands. It never runs them.

### Output

- `--json` for scripts. Exit status 0 when a process has the file open, 1 when
  none has, 2 on an error, like grep.
- `--completion bash|zsh|fish` prints a shell completion script.

### Install

Linux on amd64 or arm64. Download `culprit-linux-amd64` or
`culprit-linux-arm64` below and check it against `SHA256SUMS`, or run
`go install github.com/rrchelbi/culprit/cmd/culprit@v0.1.0`.

### Not yet

- Deleted files that are still held open, memory-mapped files and directories
  (`culprit /var/log` is refused for now).
- Writers too short-lived to catch with a scan. A future `--watch` will use
  fanotify.
