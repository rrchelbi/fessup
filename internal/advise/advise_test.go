package advise

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/proc"
	"github.com/rrchelbi/fessup/internal/scan"
)

const me = 1000

type fakeSystem struct {
	commands map[string]string
	files    map[string]string
	cmdlines map[int][]string
	statuses map[int]proc.Status
	links    map[string]string
	dirs     map[string]fakeDir
}

type fakeDir struct {
	uid, gid int
	mode     fs.FileMode
}

func (f fakeSystem) env(euid int) env {
	return env{
		euid: euid,
		run: func(name string, args ...string) (string, error) {
			if out, ok := f.commands[name+" "+strings.Join(args, " ")]; ok {
				return out, nil
			}
			return "", errors.New("exit status 1")
		},
		readFile: func(path string) ([]byte, error) {
			if s, ok := f.files[path]; ok {
				return []byte(s), nil
			}
			return nil, fs.ErrNotExist
		},
		glob: func(pattern string) ([]string, error) {
			var paths []string
			for p := range f.files {
				if strings.HasPrefix(p, strings.TrimSuffix(pattern, "*")) {
					paths = append(paths, p)
				}
			}
			slices.Sort(paths)
			return paths, nil
		},
		cmdline: func(pid int) ([]string, error) {
			if args, ok := f.cmdlines[pid]; ok {
				return args, nil
			}
			return nil, fs.ErrNotExist
		},
		status: func(pid int) (proc.Status, error) {
			if st, ok := f.statuses[pid]; ok {
				return st, nil
			}
			return proc.Status{}, fs.ErrNotExist
		},
		resolve: func(path string) (string, error) {
			if target, ok := f.links[path]; ok {
				return target, nil
			}
			return path, nil
		},
		userName:  func(uid int) string { return "user" + strconv.Itoa(uid) },
		groupName: func(gid int) string { return "group" + strconv.Itoa(gid) },
		stat: func(path string) (int, int, fs.FileMode, error) {
			if d, ok := f.dirs[path]; ok {
				return d.uid, d.gid, d.mode, nil
			}
			return 0, 0, 0o755, nil
		},
	}
}

func writer(pid, uid int, o origin.Origin) Writer {
	user := "rr3d"
	if uid == 0 {
		user = "root"
	}
	return Writer{Process: scan.Process{PID: pid, UID: uid, User: user}, Origin: o}
}

func adviseOne(t *testing.T, e env, ws ...Writer) Advice {
	t.Helper()
	advice := e.adviseAll(ws)
	if len(advice) != 1 {
		t.Fatalf("got %d pieces of advice, want 1: %+v", len(advice), advice)
	}
	return advice[0]
}

func checkAdvice(t *testing.T, got Advice, commands []string, notes ...string) {
	t.Helper()
	if !slices.Equal(got.Commands, commands) {
		t.Errorf("commands = %q, want %q", got.Commands, commands)
	}
	if len(got.Notes) != len(notes) {
		t.Errorf("notes = %q, want %d containing %q", got.Notes, len(notes), notes)
		return
	}
	for i, n := range notes {
		if !strings.Contains(got.Notes[i], n) {
			t.Errorf("note %d = %q, want it to contain %q", i, got.Notes[i], n)
		}
	}
}

func TestSystemServiceGroupsProcesses(t *testing.T) {
	sys := fakeSystem{commands: map[string]string{
		"systemctl show --property=Restart,TriggeredBy -- nginx.service": "Restart=always\nTriggeredBy=\n",
	}}
	o := origin.Origin{Kind: origin.KindService, Unit: "nginx.service"}
	a := adviseOne(t, sys.env(me), writer(10, 0, o), writer(11, 0, o))
	if !slices.Equal(a.PIDs, []int{10, 11}) {
		t.Errorf("PIDs = %v", a.PIDs)
	}
	checkAdvice(t, a, []string{"sudo systemctl stop nginx.service"}, "Restart=always")

	checkAdvice(t, adviseOne(t, sys.env(0), writer(10, 0, o)),
		[]string{"systemctl stop nginx.service"}, "Restart=always")
}

func TestServiceStartedByTimer(t *testing.T) {
	sys := fakeSystem{commands: map[string]string{
		"systemctl show --property=Restart,TriggeredBy -- backup.service": "Restart=no\nTriggeredBy=backup.timer\n",
	}}
	o := origin.Origin{Kind: origin.KindService, Unit: "backup.service"}
	checkAdvice(t, adviseOne(t, sys.env(0), writer(10, 0, o)),
		[]string{"systemctl stop backup.timer backup.service"}, "Started by backup.timer")
}

func TestUserService(t *testing.T) {
	o := origin.Origin{Kind: origin.KindUserService, Unit: "demo.service"}
	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), writer(10, me, o)),
		[]string{"systemctl --user stop demo.service"})

	other := writer(10, 1001, o)
	other.Process.User = "alice"
	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), other),
		[]string{"sudo systemctl --user -M alice@ stop demo.service"})
}

const id = "776604c0442e47956f07f5e7bbad55ef4e67f6fe5814a9011754a13988643934"

const dockerInspect = "docker inspect --format " + dockerInspectFormat + " " + id

func TestDockerContainer(t *testing.T) {
	o := origin.Origin{Kind: origin.KindContainer, ContainerID: id, Runtime: "docker"}
	tests := []struct {
		name     string
		inspect  string
		commands []string
		notes    []string
	}{
		{"plain", "/web\tno\t\t\n", []string{"docker stop web"}, nil},
		{"restart always", "/web\talways\t\t\n", []string{"docker stop web"},
			[]string{"docker update --restart=no web"}},
		{"compose", "/shop-db-1\tunless-stopped\tshop\tdb\n", []string{"docker compose -p shop stop db"},
			[]string{"Compose project shop"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sys := fakeSystem{commands: map[string]string{dockerInspect: tt.inspect}}
			checkAdvice(t, adviseOne(t, sys.env(me), writer(10, 0, o)), tt.commands, tt.notes...)
		})
	}

	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), writer(10, 0, o)),
		[]string{"docker stop 776604c0442e"})
}

func TestContainerWithoutID(t *testing.T) {
	o := origin.Origin{Kind: origin.KindContainer}
	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), writer(10, 0, o)),
		[]string{"sudo kill 10"}, "docker ps")
}

func TestCronJob(t *testing.T) {
	job := "sh -c 'exec 3>>/tmp/x.log; sleep 100'"
	o := origin.Origin{Kind: origin.KindCron, Scheduler: "cron", JobPID: 20}
	cmdlines := map[int][]string{20: {"/bin/sh", "-c", job}}

	own := fakeSystem{cmdlines: cmdlines, commands: map[string]string{
		"crontab -l": "# m h dom mon dow command\n* * * * * " + job + "\n",
	}}
	checkAdvice(t, adviseOne(t, own.env(me), writer(20, me, o), writer(21, me, o)),
		[]string{"kill 20 21", "crontab -e"}, "* * * * * "+job)

	asRoot := fakeSystem{cmdlines: cmdlines, files: map[string]string{
		"/var/spool/cron/crontabs/rr3d": "* * * * * " + job + "\n",
	}}
	checkAdvice(t, adviseOne(t, asRoot.env(0), writer(20, me, o)),
		[]string{"kill 20", "crontab -e -u rr3d"}, "the crontab of rr3d")

	system := fakeSystem{cmdlines: cmdlines, files: map[string]string{
		"/etc/crontab":       "17 * * * * root cd / && run-parts --report /etc/cron.hourly\n",
		"/etc/cron.d/backup": "*/5 * * * * root " + job + "\n",
	}}
	checkAdvice(t, adviseOne(t, system.env(me), writer(20, 0, o)),
		[]string{"sudo kill 20", "sudoedit /etc/cron.d/backup"}, "/etc/cron.d/backup")

	checkAdvice(t, adviseOne(t, fakeSystem{cmdlines: cmdlines}.env(me), writer(20, me, o)),
		[]string{"kill 20"}, "Started by cron as: "+job, "was not found")
}

func TestCronJobThatExited(t *testing.T) {
	job := "date >> /tmp/x.log"
	o := origin.Origin{Kind: origin.KindCron, Scheduler: "cron", JobPID: 20, JobCmdline: []string{"/bin/sh", "-c", job}}
	own := fakeSystem{commands: map[string]string{"crontab -l": "* * * * * " + job + "\n"}}
	checkAdvice(t, adviseOne(t, own.env(me), writer(21, me, o)),
		[]string{"kill 21", "crontab -e"}, "* * * * * "+job)
}

func TestAtJob(t *testing.T) {
	o := origin.Origin{Kind: origin.KindCron, Scheduler: "atd", JobPID: 20}
	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), writer(20, me, o)),
		[]string{"kill 20"}, "atrm")
}

func TestManualAndUnknownAreKilled(t *testing.T) {
	for _, kind := range []origin.Kind{origin.KindManual, origin.KindSSH, origin.KindUnknown} {
		o := origin.Origin{Kind: kind}
		checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), writer(30, me, o), writer(31, 0, o)),
			[]string{"sudo kill 30 31"})
	}
}

func TestSeparateOriginsGetSeparateAdvice(t *testing.T) {
	ws := []Writer{
		writer(1, me, origin.Origin{Kind: origin.KindManual}),
		writer(2, me, origin.Origin{Kind: origin.KindUserService, Unit: "a.service"}),
		writer(3, me, origin.Origin{Kind: origin.KindUserService, Unit: "b.service"}),
		writer(4, me, origin.Origin{Kind: origin.KindManual}),
	}
	var got []string
	for _, a := range (fakeSystem{}).env(me).adviseAll(ws) {
		got = append(got, fmt.Sprint(a.PIDs))
	}
	if want := []string{"[1 4]", "[2]", "[3]"}; !slices.Equal(got, want) {
		t.Errorf("groups = %v, want %v", got, want)
	}
}

func TestReclaim(t *testing.T) {
	own := scan.Process{PID: 42, UID: me}
	if got := (fakeSystem{}).env(me).reclaim(own, 3); !slices.Equal(got.Commands, []string{"truncate -s 0 /proc/42/fd/3"}) {
		t.Errorf("own process: %q", got.Commands)
	}
	root := scan.Process{PID: 7, UID: 0}
	if got := (fakeSystem{}).env(me).reclaim(root, 5); !slices.Equal(got.Commands, []string{"sudo truncate -s 0 /proc/7/fd/5"}) {
		t.Errorf("root's process: %q", got.Commands)
	}
}

func TestNoReclaim(t *testing.T) {
	got := NoReclaim([]int{4, 9})
	if len(got.Commands) != 0 || !slices.Equal(got.PIDs, []int{4, 9}) || len(got.Notes) == 0 {
		t.Errorf("NoReclaim = %+v", got)
	}
}

func TestExitedWritersAreNotKilled(t *testing.T) {
	o := origin.Origin{Kind: origin.KindManual, Chain: []origin.Ancestor{{PID: 9, Comm: "bash"}}}
	gone := writer(30, me, o)
	gone.Exited = true
	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), gone, writer(31, me, o)), []string{"kill 31"})
	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), gone), []string{}, "started by bash (PID 9)")

	cron := origin.Origin{Kind: origin.KindCron, Scheduler: "atd", JobPID: 20}
	job := writer(20, me, cron)
	job.Exited = true
	checkAdvice(t, adviseOne(t, fakeSystem{}.env(me), job), []string{}, "already exited", "atrm")
}
