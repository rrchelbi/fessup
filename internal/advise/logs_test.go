package advise

import (
	"slices"
	"strings"
	"testing"

	"github.com/rrchelbi/fessup/internal/origin"
)

const (
	cid       = "b5f8794ca7e6c0ffee00b5f8794ca7e6c0ffee00b5f8794ca7e6c0ffee001234"
	dockerLog = "/var/lib/docker/containers/" + cid + "/" + cid + "-json.log"
	journal   = "/var/log/journal/c53cfc6faa1b47be9501339b355c8c0b/system.journal"
)

func daemon(pid int, comm, unit string, files ...string) Writer {
	w := writer(pid, 0, origin.Origin{Kind: origin.KindService, Unit: unit})
	w.Process.Comm = comm
	w.Files = files
	return w
}

func TestRecogniseLog(t *testing.T) {
	tests := []struct {
		path, comm string
		kind       logKind
	}{
		{dockerLog, "dockerd", logDocker},
		{dockerLog + ".1", "dockerd", logDocker},
		{"/srv/docker/containers/" + cid + "/" + cid + "-json.log", "dockerd", logDocker},
		{"/var/lib/docker/containers/" + cid + "/local-logs/container.log", "dockerd", logDocker},
		{"/var/lib/containers/storage/overlay-containers/" + cid + "/userdata/ctr.log", "conmon", logPodman},
		{"/var/log/pods/default_web-5d9c_0f1e/nginx/0.log", "containerd", logKubernetes},
		{"/var/log/pods/default_web-5d9c_0f1e/nginx/2.log.20261218-101500", "conmon", logKubernetes},
		{journal, "systemd-journal", logJournal},
		{"/run/log/journal/c53cfc6faa1b47be9501339b355c8c0b/system.journal", "systemd-journal", logJournal},
		{"/var/log/journal/c53cfc6faa1b47be9501339b355c8c0b/user-1000.journal", "systemd-journal", logJournal},
	}
	for _, tt := range tests {
		l, ok := recogniseLog(tt.path, tt.comm)
		if !ok || l.kind != tt.kind {
			t.Errorf("recogniseLog(%q, %q) = %v, %v; want %s", tt.path, tt.comm, l.kind, ok, tt.kind)
		}
	}

	notLogs := []struct{ path, comm string }{
		// Not the daemon that writes such logs.
		{dockerLog, "python3"},
		{journal, "cat"},
		// The two IDs must be the same container's.
		{"/var/lib/docker/containers/" + cid + "/" + strings.Repeat("a", 64) + "-json.log", "dockerd"},
		// A file of dockerd's own.
		{"/var/lib/docker/containers/" + cid + "/hostconfig.json", "dockerd"},
		{"/var/log/app.log", "dockerd"},
	}
	for _, tt := range notLogs {
		if l, ok := recogniseLog(tt.path, tt.comm); ok {
			t.Errorf("recogniseLog(%q, %q) = %+v, want no log", tt.path, tt.comm, l)
		}
	}

	l, _ := recogniseLog("/var/log/pods/kube-system_coredns-7db6_0f1e/coredns/0.log", "containerd")
	if l.namespace != "kube-system" || l.pod != "coredns-7db6" || l.container != "coredns" {
		t.Errorf("kubernetes log = %+v", l)
	}
}

func TestDockerLogAdvisesTheContainerNotDocker(t *testing.T) {
	tests := []struct {
		name     string
		inspect  string
		commands []string
		notes    []string
	}{
		{
			name:     "unlimited",
			inspect:  "/web\tno\t\t\tjson-file\t\t\n",
			commands: []string{"docker stop web", "sudo truncate -s 0 " + dockerLog},
			notes:    []string{"stopping docker itself would stop every container", "--log-opt max-size=10m"},
		},
		{
			name:     "compose",
			inspect:  "/shop-web-1\talways\tshop\tweb\tjson-file\t\t\n",
			commands: []string{"docker compose -p shop stop web", "sudo truncate -s 0 " + dockerLog},
			notes: []string{"dockerd writes what container shop-web-1 prints", "Compose project shop",
				"Restart policy always", "to service web, then run docker compose -p shop up -d web"},
		},
		{
			name:     "capped",
			inspect:  "/web\tno\t\t\tjson-file\t100m\t\n",
			commands: []string{"docker stop web", "sudo truncate -s 0 " + dockerLog},
			notes:    []string{"stopping docker", "capped at max-size=100m, max-file=1"},
		},
		{
			name:     "inspect fails",
			commands: []string{"docker stop " + cid[:12], "sudo truncate -s 0 " + dockerLog},
			notes:    []string{"container " + cid[:12] + " prints"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sys := fakeSystem{commands: map[string]string{}}
			if tt.inspect != "" {
				sys.commands["docker inspect --format "+dockerInspectFormat+" "+cid] = tt.inspect
			}
			a := adviseOne(t, sys.env(me), daemon(812, "dockerd", "docker.service", dockerLog))
			checkAdvice(t, a, tt.commands, tt.notes...)
			if !slices.Equal(a.PIDs, []int{812}) || !strings.HasPrefix(a.Origin, "log of docker ") {
				t.Errorf("advice = %+v", a)
			}
		})
	}
}

func TestDockerLogThroughSymlink(t *testing.T) {
	link := "/var/log/containers/web.log"
	sys := fakeSystem{links: map[string]string{link: dockerLog}}
	a := adviseOne(t, sys.env(0), daemon(812, "dockerd", "docker.service", link))
	checkAdvice(t, a, []string{"docker stop " + cid[:12], "truncate -s 0 " + dockerLog}, "stopping docker")
}

func TestDaemonWritingItsOwnFileIsStillStopped(t *testing.T) {
	sys := fakeSystem{commands: map[string]string{
		"systemctl show --property=Restart,TriggeredBy -- docker.service": "Restart=always\n",
	}}
	a := adviseOne(t, sys.env(0), daemon(812, "dockerd", "docker.service", "/var/lib/docker/engine.log"))
	checkAdvice(t, a, []string{"systemctl stop docker.service"}, "Restart=always")
}

func TestWatchedDaemonGetsAdvicePerLog(t *testing.T) {
	other := strings.Repeat("c", 64)
	otherLog := "/var/lib/docker/containers/" + other + "/" + other + "-json.log"
	manual := writer(20, 0, origin.Origin{Kind: origin.KindManual})
	manual.Files = []string{"/var/lib/docker/containers/notes.txt"}
	advice := fakeSystem{}.env(0).adviseAll([]Writer{
		daemon(812, "dockerd", "docker.service", dockerLog, otherLog), manual,
	})
	var origins []string
	for _, a := range advice {
		origins = append(origins, a.Origin)
	}
	want := []string{"manual", "log of docker " + cid[:12] + ", written by dockerd", "log of docker " + other[:12] + ", written by dockerd"}
	if !slices.Equal(origins, want) {
		t.Errorf("origins = %q, want %q", origins, want)
	}
}

func TestPodmanLog(t *testing.T) {
	path := "/var/lib/containers/storage/overlay-containers/" + cid + "/userdata/ctr.log"
	sys := fakeSystem{commands: map[string]string{"podman inspect --format {{.Name}} " + cid: "api\n"}}
	w := daemon(900, "conmon", "", path)
	w.Process.UID = me
	a := adviseOne(t, sys.env(me), w)
	checkAdvice(t, a, []string{"podman stop api", "truncate -s 0 " + path}, "conmon writes what container api prints", "log_size_max")
}

func TestKubernetesLog(t *testing.T) {
	path := "/var/log/pods/shop_web-5d9c_0f1e/nginx/0.log"
	a := adviseOne(t, fakeSystem{}.env(me), daemon(700, "containerd", "containerd.service", path))
	if a.Origin != "log of container nginx in pod shop/web-5d9c, written by containerd" {
		t.Errorf("origin = %q", a.Origin)
	}
	checkAdvice(t, a, []string{"sudo truncate -s 0 " + path}, "stopping it would stop every container", "kubectl -n shop get pod web-5d9c")
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/var/log/a.log":    "/var/log/a.log",
		"/var/log/my log":   "'/var/log/my log'",
		"/var/log/it's.log": `'/var/log/it'\''s.log'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

const journalctlLoud = "journalctl --quiet --no-pager --since=" + loudWindow + " --lines=" + loudEntries +
	" --output=json --output-fields=_SYSTEMD_UNIT,_SYSTEMD_USER_UNIT,_UID,SYSLOG_IDENTIFIER,_COMM,MESSAGE"

func TestJournalNamesWhatLogsMost(t *testing.T) {
	entries := strings.Repeat(`{"_SYSTEMD_UNIT":"spam.service","MESSAGE":"0123456789"}`+"\n", 300) +
		strings.Repeat(`{"_SYSTEMD_UNIT":"session-3.scope","SYSLOG_IDENTIFIER":"sudo","MESSAGE":"x"}`+"\n", 400) +
		`{"SYSLOG_IDENTIFIER":"kernel","MESSAGE":[104,105]}` + "\n" +
		"not json\n"
	sys := fakeSystem{
		commands: map[string]string{
			journalctlLoud: entries,
			"systemctl show --property=Restart,TriggeredBy -- spam.service": "Restart=on-failure\n",
		},
		files: map[string]string{
			"/etc/systemd/journald.conf":                    "[Journal]\nSystemMaxUse=8G\n",
			"/usr/lib/systemd/journald.conf.d/10-size.conf": "[Journal]\nSystemMaxUse=1G\n",
			"/etc/systemd/journald.conf.d/10-size.conf":     "[Journal]\n#SystemMaxUse=3G\nSystemMaxUse=2G\n",
		},
	}
	advice := sys.env(0).adviseAll([]Writer{daemon(300, "systemd-journal", "systemd-journald.service", journal)})
	if len(advice) != 2 {
		t.Fatalf("advice = %+v, want the journal and the service logging most", advice)
	}
	checkAdvice(t, advice[0], []string{"journalctl --rotate --vacuum-size=500M"},
		"stopping it would stop logging", "--rotate first closes this one", "at most SystemMaxUse=2G",
		"Logging most in the last minute: spam.service (300 entries, 2.9 KiB), sudo (400 entries, 400 B), kernel (1 entry, 2 B).")
	if advice[1].Origin != "service spam.service, which logs most" {
		t.Errorf("origin = %q", advice[1].Origin)
	}
	checkAdvice(t, advice[1], []string{"systemctl stop spam.service"}, "Restart=on-failure")
}

func TestJournalWithoutReadableEntries(t *testing.T) {
	w := daemon(300, "systemd-journal", "systemd-journald.service",
		"/run/log/journal/c53cfc6faa1b47be9501339b355c8c0b/system.journal")
	a := adviseOne(t, fakeSystem{}.env(me), w)
	checkAdvice(t, a, []string{"sudo journalctl --rotate --vacuum-size=500M"},
		"stopping it", "--rotate", "RuntimeMaxUse is not set")
}

func TestJournalLoudestUserService(t *testing.T) {
	sys := fakeSystem{commands: map[string]string{
		journalctlLoud: `{"_SYSTEMD_USER_UNIT":"chatty.service","_UID":"1001","MESSAGE":"hello"}` + "\n",
		"systemctl --user -M user1001@ show --property=Restart,TriggeredBy -- chatty.service": "Restart=no\n",
	}}
	advice := sys.env(me).adviseAll([]Writer{daemon(300, "systemd-journal", "systemd-journald.service", journal)})
	if len(advice) != 2 {
		t.Fatalf("advice = %+v", advice)
	}
	if !strings.Contains(advice[0].Notes[3], "of the entries you can read: user service chatty.service") {
		t.Errorf("notes = %q", advice[0].Notes)
	}
	checkAdvice(t, advice[1], []string{"sudo systemctl --user -M user1001@ stop chatty.service"})
}
