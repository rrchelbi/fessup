# fessup

A file is filling up your disk. `fessup <path>` tells you **who** is writing
to it, **what started them**, **how fast** it grows, and **how to stop them**.

Linux only.

```
$ fessup -w /var/log/demo/app.log
/var/log/demo/app.log (device 0:33, inode 3550)

PID    PPID   USER  FD  MODE        WRITING  ORIGIN                                COMMAND
10371  1384   rr3d  3   w (append)  yes      user service fessup-offender.service  /bin/sh offenders/steady.sh /var/log/demo/app.log
10464  10434  rr3d  3   w (append)  yes      docker b5f8794ca7e6                   sh -c exec 3>>'/logs/app.log'; while :; do echo container >&3; sleep 0.1; done
10516  10247  rr3d  3   w (append)  yes      ssh                                   /bin/sh offenders/steady.sh /var/log/demo/app.log
10613  10464  rr3d  3   w (append)  idle     docker b5f8794ca7e6                   sleep 0.1

Growth:  +262 B/s over 3.0s (1.3 KiB → 2.1 KiB)
Disk:    1.7 GiB available, full in about 79 days at this rate

To stop it (fessup has not run any of these):

  user service fessup-offender.service, PID 10371
    $ systemctl --user stop fessup-offender.service
    Restart=always: killing its processes would only restart them.

  docker b5f8794ca7e6, PIDs 10464 10613
    $ docker stop fessup-offender
    Restart policy always: it comes back when Docker restarts; docker update --restart=no fessup-offender prevents that.

  ssh, PID 10516
    $ kill 10516
```

## Install

Download a binary from the
[releases](https://github.com/rrchelbi/fessup/releases) (Linux amd64 and
arm64; check it against `SHA256SUMS`):

```
curl -LO https://github.com/rrchelbi/fessup/releases/latest/download/fessup-linux-amd64
install -m 755 fessup-linux-amd64 ~/.local/bin/fessup
```

Or with Go 1.27 or later:

```
go install github.com/rrchelbi/fessup/cmd/fessup@latest
```

To build from a checkout:

```
go build -o bin/fessup ./cmd/fessup
```

Or, with [Task](https://taskfile.dev), `task build`, which also stamps the
version. `task` lists the other tasks. The tools `task lint` uses are pinned
in `mise.toml`; `mise install` gets them.

## Usage

```
fessup [flags] <file or dir>
fessup --deleted [flags] [dir]
fessup --watch [flags] <file or dir>
fessup --top [flags] [path]
fessup --largest [flags] [path]

  -w, --writers             only show descriptors open for writing
      --json                print the result as JSON
      --deleted             list deleted files still held open, optionally under dir
      --watch               report processes as they write, until Ctrl-C or for --sample (needs root)
      --top                 find the files growing fastest on the filesystem holding path, / by default (needs root)
      --largest             list the files and directories using the most space under path, / by default
  -n, --count int           with --largest, how many files and directories to list (default 15)
  -x, --one-file-system     with --top or --largest, leave out the filesystems mounted below path
      --sample duration     how long to watch the file grow; 0 to skip (default 3s)
      --completion shell    print a completion script for bash, zsh or fish
  -V, --version             print the version
```

Ctrl-C during sampling stops it early and still prints the report. The exit
status is 0 if a process has the file open (with `-w`, open for writing), 1 if
none has, and 2 on an error or wrong usage, so scripts can test for it like
with grep.

Run it as root to see every process. Without root, fessup cannot read the
open files of other users' processes; it says how many it skipped.

fessup only prints the commands to stop a writer. It never runs them.

## What it reports

**Origin.** What started each writer:

| Origin | Means | Suggested fix |
|---|---|---|
| `service nginx.service` | a systemd system service | `systemctl stop`, plus its timer if one starts it |
| `user service foo.service` | a systemd user service | `systemctl --user stop` |
| `docker 3f2a9c1b7e4d` | a container (also Podman and Kubernetes) | `docker stop`, or `docker compose stop` for Compose |
| `cron` | a cron or `at` job | `kill`, and the crontab line to remove |
| `ssh` | started from an SSH login | `kill` |
| `manual`, `manual (tmux)` | started from a local shell or inside tmux/screen | `kill` |
| `unknown` | none of the above could be recognised | `kill` |

**Writing.** Whether each write descriptor actually wrote during sampling, or
is just held open.

**Memory mappings.** A process can write to a file through a shared memory
mapping, as databases and journald do, with no descriptor at all. Such a
process shows as a `mem` row with mode `rw (shared)`, and gets advice like any
other writer. Its writes move no offset and often leave the size alone, so
WRITING shows `?` for it. A read-only mapping shows as `r` and is left out by
`-w`.

**Directories.** `fessup /var/log` does the same for every file under the
directory that a process holds open, and also lists files that grew while no
process held them, fastest growing first. Files are matched by device and
inode, so one reached through a bind mount still counts. A directory with
more than 100,000 files is refused; pick a narrower one.

**Logs written for others.** Some daemons write the logs of other programs:
dockerd those of its containers, containerd or CRI-O those of Kubernetes pods,
conmon those of Podman containers, and systemd-journald those of every
service. Stopping one of them would stop everything it serves, so fessup
recognises their log files by path and advises about the program the log
belongs to instead:

- A container's log (`/var/lib/docker/containers/<id>/<id>-json.log`, and
  Podman's `ctr.log`) gets the command to stop that container, a `truncate`
  that empties the log while it keeps running, and, when the log has no
  `max-size`, how to give it one, in the Compose file for a Compose service.
- A pod's log under `/var/log/pods` gets the pod and container it belongs
  to, a `truncate`, and how to find the workload that owns the pod.
- A journal file gets `journalctl --rotate --vacuum-size`, the
  `SystemMaxUse=` that limits the journal now and how to lower it, and the
  services that logged most in the last minute, with how to stop the first.

**Rotated logs.** After logrotate renames `app.log` to `app.log.1` and
creates a new `app.log`, a writer that held the old file open keeps filling
`app.log.1`, and `app.log` stays empty. fessup flags such a file, whether it
was renamed (`.1`, `-20261217`, `.old` and the like) or deleted, once another
file has its name. Instead of how to stop the writers, it says how to make
them write to the new file: `systemctl reload` for a service that supports
it, `kill -HUP` for a process that handles SIGHUP, a restart otherwise. If an
entry in `/etc/logrotate.d` covers the log, it names it and suggests
`copytruncate`, so it does not happen again. Asked about the empty new
`app.log`, fessup points to the old file still being written.

**Logs nothing rotates.** A log that grows while no logrotate entry covers
it is never trimmed. For a file that grew while sampled and looks like a log
(a `.log` file, or anything under `/var/log`), fessup checks
`/etc/logrotate.conf` and `/etc/logrotate.d`, and when no entry matches it
prints one to add: weekly, 4 copies kept, compressed, rotated early past
100M, with `copytruncate` so the writers need not reopen the log, and `su`
when a user other than root owns the directory. It never replaces an entry
already there, and gives `logrotate --debug` to check the new one. Logs in
`/tmp` and the like, rotated copies, and logs a daemon rotates itself
(containers', the journal) are left out.

**Deleted files.** `df` says the disk is full but `du` can't find what is using
it: a process still holds a file that was deleted, and its space only comes back
once the file is closed. `fessup --deleted` lists every such file, largest
first, with the same origin, growth and advice, plus a `truncate` command that
frees the space at once without stopping anything. A file some process maps
into memory gets a warning instead: truncating it would crash that process.
Give a directory, such as `fessup --deleted /var/log`, to keep only the files
that were under it. A deleted file that is only mapped, such as a library
replaced by an upgrade, is left out.

**Watching.** A scan only sees processes that have the file open at that
moment. A cron job running `date >> file` once a minute holds it for a few
milliseconds. `sudo fessup --watch /var/log/app.log` instead reports each
process as it writes, until Ctrl-C (or for `--sample`, if given), then lists
them all with their origin, whether they are still running and how to stop
them. For a writer that already exited, the advice names what started it,
such as its crontab line or parent process. Given a directory, it watches every
file under it; subdirectories created during the watch are not covered.

**Which file.** When the disk is filling up and you don't know which file is
to blame, `sudo fessup --top` watches the whole filesystem holding `/` (or
the path given) for 10 seconds, or for `--sample`, and lists the files that
grew, fastest first:

```
$ sudo fessup --top /var
fessup: watching the filesystem holding /var for growing files, for 10s; Ctrl-C to stop early
Watched the filesystem holding /var (device 259:2) for 10.0s.
2 files grew, fastest first.
14 more files were written without growing.

RATE       GREW      SIZE      WRITERS              FILE
2.1 KiB/s  21.0 KiB  1.3 MiB   10371 sh             /var/log/demo/app.log
512 B/s    5.0 KiB   88.0 KiB  812 systemd-journal  /var/log/journal/3f2a/system.journal

Disk:  1.7 GiB available, full in about 8 days at 2.6 KiB/s, all these files together
```

The disks mounted below the path are watched too, such as a separate `/home`
under `/`, each with a `Disk:` line of its own when a file on it grew; `-x`
keeps to the filesystem holding the path. So is tmpfs, as `/tmp` often is,
but not under `/dev` or `/run`. Kernel filesystems, read-only images such as
snaps, and network shares are left out.

followed by how to stop the writers of the fastest one. Writers that open
and close the file on each write are seen too. A file written without
growing, as a database overwrites its pages, is only counted. A writer that
exits at once can go unidentified, counted as `gone`; `fessup --watch` on
that file names it. Writes through a memory mapping are not seen.

**Already full.** `--top` only sees files that grow while it watches. When
the disk filled up overnight and nothing is writing any more, `fessup
--largest` walks the filesystem holding `/` (or the path given), and the disks
mounted below it as `--top` does, and lists the files and the directories
using the most space, with who holds those files open:

```
$ sudo fessup --largest /var
fessup: looking through /var for the largest files; Ctrl-C to stop
Looked through 412,331 files using 38.2 GiB under /var.

USED      MODIFIED       HELD BY                      FILE
12.0 GiB  2 minutes ago  812 dockerd (w)              /var/lib/docker/containers/3f2a…/3f2a…-json.log
4.1 GiB   3 days ago     -                            /var/lib/postgresql/16/main/base/16384/2613
1.9 GiB   1 hour ago     10371 java (w), 10422 tail   /var/log/app/app.log

USED      FILES  DIRECTORY (the files directly in it)
12.0 GiB  3      /var/lib/docker/containers/3f2a…
2.3 GiB   41     /var/log/app

Disk:  /var  1.7 GiB available of 50.0 GiB

1 file deleted but still held open uses 3.0 GiB more, which no walk can find: fessup --deleted /var lists them.
```

followed by how to stop the writers of the largest file being written to,
and a logrotate entry for the largest log nothing rotates. `(w)` marks a
process writing to the file. Directories count only the files directly in
them, so a directory of logs stands out from its parents. Space is what the
file's blocks use, so a sparse file counts for what it really takes, and a
file with several hard links counts once. `-n` sets how many files and
directories to list, 15 by default. Run it as root to read every directory.

**Growth.** How fast the file grew while sampled, and when the filesystem will
be full at that rate. A file that grows while no process holds it open has a
writer that opens and closes it on each write, such as `echo >> file`.

## How it works

- **Scan.** Walk `/proc/<pid>/fd` and compare each descriptor's device and
  inode with the file's, so hard links, symlinks and bind mounts all match.
  The access mode comes from `/proc/<pid>/fdinfo`. `/proc/<pid>/maps` adds
  the processes that map the file into memory.
- **Origin.** Combine the process's cgroup, which survives reparenting and
  names services and containers, with its parent chain, which shows cron, SSH,
  tmux or a shell. A job whose parent exited is still matched to its SSH login
  through `/run/systemd/sessions`.
- **Growth.** Sample the size through an `O_PATH` descriptor, which follows
  the inode through renames, and divide the free space from `statfs` by the
  rate. A descriptor whose offset moved is an active writer.
- **Watch.** fanotify reports each open and each write of the file. Every
  open waits while fessup reads the process and its origin, so even a
  writer that exits right away is identified. A write does not wait, so a
  process that inherits the file already open, like `date` in
  `date >> file`, can exit before fessup sees it; fessup then names who
  opened the file, such as the shell. This needs root.
- **Top.** fanotify reports every write on the filesystem, and on each one
  mounted below the path that `/proc/self/mountinfo` lists, and each file's
  size is read when it is written to. Nothing waits for fessup here, since
  holding up every open on a whole filesystem could hang the machine.
- **Advice.** Read `systemctl show`, `docker inspect` and the crontabs to pick
  the right command, and print it.

## Try it

[`offenders/`](offenders) holds small misbehaving writers. Each takes the file
to write to:

| Script | Writes | Shows |
|---|---|---|
| `steady.sh` | a line every 100 ms, file held open | a manual run |
| `reopen.sh` | a line every 100 ms with `>>` | a writer fessup can't catch open |
| `service.sh` | `steady.sh` as a user service with `Restart=always` | a service that comes back when killed |
| `container.sh` | from a Docker container with `--restart always` | a container |
| `cron.sh install` | `steady.sh` every minute from your crontab | a cron job (`cron.sh remove` undoes it) |
| `rotated.sh` | a line every 100 ms, then rotates its own log and keeps writing to the old one | a rotated log (`kill -HUP` makes it reopen it) |
| `deleter.sh` | to a log it deleted | a deleted file still filling the disk (`fessup --deleted`) |
| `flicker.sh` | a line every 200 ms, each from a new `date` process | a writer only `--watch` can catch |
| `chatty-container.sh` | to stdout from a container with no log limit; takes no file, prints its log's path | a container's log, written by dockerd (as root) |
| `chatty-service.sh` | long lines to the journal from a system service; takes no file | the service logging most (as root) |
| `mapper.py` | through a shared memory mapping, like a database | a `mem` row |

```
offenders/service.sh /tmp/demo.log
fessup /tmp/demo.log
systemctl --user stop fessup-offender
```

## Tests

```
task test               # unit tests, with the race detector
task test:integration   # also runs the offenders; needs systemd user services and Docker
task test:root          # the tests that need root (--watch, daemon logs); runs them with sudo
task lint               # gofmt, go mod tidy, go vet, golangci-lint, shellcheck, actionlint
task ci                 # lint, tests and build, as CI runs them
FESSUP_TEST_CRON=1 go test -tags integration -run Cron ./cmd/fessup   # edits your crontab
```

To release, add a section for the version to `CHANGELOG.md`
(`task release:notes TAG=v0.1.0` previews it), then push a tag such as
`v0.1.0`. `.github/workflows/release.yml` runs `task ci`, builds the binaries
with `task dist` and publishes them as a GitHub release with that section as
its notes. It refuses a tag that has no section. CI (`.github/workflows/ci.yml`)
runs `task lint`, `task test` and the amd64 and arm64 builds, and in a
separate job the integration tests and `task test:root`.

## Contributing

- `main` only holds releases. `develop` collects finished work until the next
  release.
- Start each change from `develop` on a branch named for what it changes, such
  as `feat/directory-mode` or `fix/cron-lookup`, and merge it back into
  `develop` through a pull request once CI passes.
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org):
  `feat(scan): …`, `fix: …`, `docs: …`, `ci: …`. Add each user-visible change
  to `[Unreleased]` in `CHANGELOG.md`.
- To release, rename `[Unreleased]` to the version on `develop`, merge `develop`
  into `main`, and push a tag such as `v0.2.0` from `main`.

## License

MIT, see [LICENSE](LICENSE).

## Not yet

- Watching with eBPF, which would also count the bytes each process writes.
