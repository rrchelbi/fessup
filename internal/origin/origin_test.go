package origin

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

const dockerID = "776604c0442e47956f07f5e7bbad55ef4e67f6fe5814a9011754a13988643934"

func TestParseCgroup(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want cgroup
	}{
		{"system service", "0::/system.slice/nginx.service\n",
			cgroup{unit: "nginx.service"}},
		{"template instance", "0::/system.slice/system-getty.slice/getty@tty1.service\n",
			cgroup{unit: "getty@tty1.service"}},
		{"user service", "0::/user.slice/user-1000.slice/user@1000.service/app.slice/fessup-probe.service\n",
			cgroup{unit: "fessup-probe.service", underUserManager: true}},
		{"login session", "0::/user.slice/user-1000.slice/session-21.scope\n",
			cgroup{unit: "session-21.scope"}},
		{"docker, systemd driver", "0::/system.slice/docker-" + dockerID + ".scope\n",
			cgroup{unit: "docker-" + dockerID + ".scope", containerID: dockerID, runtime: "docker"}},
		{"docker, cgroupfs driver", "0::/docker/" + dockerID + "\n",
			cgroup{containerID: dockerID, runtime: "docker"}},
		{"podman", "0::/user.slice/user-1000.slice/user@1000.service/user.slice/libpod-" + dockerID + ".scope/container\n",
			cgroup{unit: "libpod-" + dockerID + ".scope", underUserManager: true, containerID: dockerID, runtime: "podman"}},
		{"kubernetes", "0::/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1.slice/cri-containerd-" + dockerID + ".scope\n",
			cgroup{unit: "cri-containerd-" + dockerID + ".scope", containerID: dockerID, runtime: "kubernetes"}},
		{"not a container id", "0::/system.slice/docker-1234.scope\n",
			cgroup{unit: "docker-1234.scope"}},
		{"cgroup v1 only", "12:pids:/user.slice\n1:name=systemd:/user.slice/session-2.scope\n",
			cgroup{}},
		{"hybrid v1 and v2", "1:name=systemd:/system.slice/cron.service\n0::/system.slice/cron.service\n",
			cgroup{unit: "cron.service"}},
	}
	for _, tt := range tests {
		if got := parseCgroup(tt.in); got != tt.want {
			t.Errorf("%s: parseCgroup = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func chainOf(comms ...string) []Ancestor {
	chain := make([]Ancestor, len(comms))
	for i, c := range comms {
		chain[i] = Ancestor{PID: 100 - i, Comm: c}
	}
	return chain
}

func self(comm string) Ancestor { return Ancestor{PID: 500, Comm: comm} }

func TestClassify(t *testing.T) {
	session := cgroup{unit: "session-21.scope"}
	tests := []struct {
		name         string
		self         Ancestor
		cg           cgroup
		chain        []Ancestor
		loginService string
		want         string
	}{
		{"system service", self("nginx"), cgroup{unit: "nginx.service"},
			chainOf("systemd"), "", "service nginx.service"},
		{"service started through sh -c", self("python3"), cgroup{unit: "app.service"},
			chainOf("sh", "systemd"), "", "service app.service"},
		{"user service", self("sleep"), cgroup{unit: "fessup-probe.service", underUserManager: true},
			chainOf("systemd", "systemd"), "", "user service fessup-probe.service"},
		{"docker container", self("sleep"), cgroup{unit: "docker-x.scope", containerID: dockerID, runtime: "docker"},
			chainOf("containerd-shim", "systemd"), "", "docker 776604c0442e"},
		{"container seen only through its shim", self("sleep"), cgroup{},
			chainOf("containerd-shim", "systemd"), "", "container"},
		{"cron job inside cron.service", self("logger"), cgroup{unit: "cron.service"},
			chainOf("sh", "cron", "cron", "systemd"), "", "cron"},
		{"cron daemon itself", self("cron"), cgroup{unit: "cron.service"},
			chainOf("systemd"), "", "service cron.service"},
		{"ssh login", self("python3"), session,
			chainOf("zsh", "sshd-session", "sshd-session", "sshd", "systemd"), "sshd", "ssh"},
		{"ssh job reparented to init", self("python3"), session,
			chainOf("systemd"), "sshd", "ssh"},
		{"tmux inside an ssh login", self("python3"), session,
			chainOf("bash", "tmux: server", "systemd"), "sshd", "manual (tmux)"},
		{"local terminal", self("python3"), session,
			chainOf("bash", "login", "systemd"), "login", "manual"},
		{"desktop app", self("code"), cgroup{unit: "app-gnome-code-42.scope", underUserManager: true},
			chainOf("systemd", "systemd"), "", "manual"},
		{"nothing to go on", self("mystery"), cgroup{},
			chainOf("systemd"), "", "unknown"},
	}
	for _, tt := range tests {
		if got := classify(tt.self, tt.cg, tt.chain, tt.loginService).String(); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestClassifyCronJob(t *testing.T) {
	chain := []Ancestor{{100, "sh"}, {99, "cron"}, {98, "cron"}, {1, "systemd"}}
	o := classify(self("logger"), cgroup{unit: "cron.service"}, chain, "")
	if o.Scheduler != "cron" || o.JobPID != 100 {
		t.Errorf("job below sh: %+v", o)
	}
	o = classify(self("sh"), cgroup{unit: "cron.service"}, chain[1:], "")
	if o.Scheduler != "cron" || o.JobPID != 500 {
		t.Errorf("job is the writer: %+v", o)
	}
	o = classify(self("sleep"), cgroup{unit: "session-3.scope"}, chainOf("systemd"), "crond")
	if o.Kind != KindCron || o.Scheduler != "crond" || o.JobPID != 0 {
		t.Errorf("reparented job: %+v", o)
	}
}

func TestDetectChild(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	o, err := Detect(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Chain) < 2 || o.Chain[0].PID != os.Getpid() || o.Chain[1].PID != os.Getppid() {
		t.Errorf("chain = %+v, want it to start with %d, %d", o.Chain, os.Getpid(), os.Getppid())
	}
	if last := o.Chain[len(o.Chain)-1]; last.PID != 1 {
		t.Errorf("chain ends at %+v, want PID 1", last)
	}
}

func TestDetectGoneProcess(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := Detect(cmd.Process.Pid); err == nil {
		t.Error("Detect succeeded for an exited process")
	}
}

func TestDetectUserService(t *testing.T) {
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("systemd-run not installed")
	}
	unit := "fessup-test-" + strconv.Itoa(os.Getpid())
	if out, err := exec.Command("systemd-run", "--user", "--unit", unit, "sleep", "30").CombinedOutput(); err != nil {
		t.Skipf("no user systemd: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command("systemctl", "--user", "stop", unit).Run() })

	pid := waitForPID(t, "systemctl", "--user", "show", "-p", "MainPID", "--value", unit)
	o, err := Detect(pid)
	if got, want := o.String(), "user service "+unit+".service"; err != nil || got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestDetectDockerContainer(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not installed")
	}
	if exec.Command("docker", "image", "inspect", "alpine:3").Run() != nil {
		t.Skip("alpine:3 image not pulled")
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "alpine:3", "sleep", "30").Output()
	if err != nil {
		t.Skipf("docker run: %v", err)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() { exec.Command("docker", "stop", "-t", "0", id).Run() })

	pid := waitForPID(t, "docker", "inspect", "-f", "{{.State.Pid}}", id)
	o, err := Detect(pid)
	if err != nil {
		t.Fatal(err)
	}
	if o.Kind != KindContainer || o.ContainerID != id || o.Runtime != "docker" {
		t.Errorf("got %+v, want docker container %s", o, id)
	}
}

func waitForPID(t *testing.T, name string, args ...string) int {
	t.Helper()
	for range 50 {
		out, err := exec.Command(name, args...).Output()
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && pid > 0 {
			return pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s %v never reported a PID", name, args)
	return 0
}
