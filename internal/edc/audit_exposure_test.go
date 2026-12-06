package edc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// ip 표만 drop하면 IPv6는 열려 있다. inet 표는 두 계열을 함께 거른다. Oracle Cloud와 Ubuntu에서 흔한 모양이다.
func TestParseNftInputChainsSplitsIPv6(t *testing.T) {
	v4Only := parseNftInputChains(`table ip filter {
	chain INPUT {
		type filter hook input priority filter; policy drop;
		tcp dport 22 accept
	}
}
table ip6 filter {
	chain INPUT {
		type filter hook input priority filter; policy accept;
		jump ts-input
	}
}`)
	if !v4Only.Drops || v4Only.Chains != 2 || !v4Only.V6Known || v4Only.V6Chains != 1 || v4Only.V6Rules != 1 || v4Only.V6Drops {
		t.Fatalf("ip + ip6 = %+v", v4Only)
	}
	both := parseNftInputChains(`table inet filter {
	chain input {
		type filter hook input priority filter; policy accept;
		ct state established accept
		drop
	}
}`)
	if !both.Drops || !both.V6Drops || both.V6Chains != 1 {
		t.Fatalf("inet = %+v", both)
	}
}

func TestAuditIPv6Open(t *testing.T) {
	public := netip.MustParseAddr("2603:c020:4000::51")
	tailscale := netip.MustParseAddr("fd7a:115c:a1e0::ce3a:ee7d")
	listen := []listenSocket{
		{Proto: "tcp", Address: "*", Port: 3000, Process: "docker-proxy"},
		{Proto: "tcp", Address: "::", Port: 111, Process: "rpcbind"},
		{Proto: "tcp", Address: "::1", Port: 5432, Process: "postgres"},
		{Proto: "tcp", Address: "127.0.0.1", Port: 6379, Process: "redis"},
	}
	open := auditFirewall{Tool: "iptables", Drops: true, V6Known: true, V6Chains: 1, V6Rules: 1}
	for name, test := range map[string]struct {
		facts auditFacts
		want  Status
	}{
		"tailscale only":          {auditFacts{Addrs: []netip.Addr{tailscale, netip.MustParseAddr("fe80::1")}, Firewall: open, Listen: listen}, StatusPass},
		"public and open":         {auditFacts{Addrs: []netip.Addr{public, tailscale}, Firewall: open, Listen: listen}, StatusWarn},
		"public, nothing listens": {auditFacts{Addrs: []netip.Addr{public}, Firewall: open, Listen: listen[2:]}, StatusPass},
		"public, ipv6 drops":      {auditFacts{Addrs: []netip.Addr{public}, Firewall: auditFirewall{Tool: "nftables", V6Known: true, V6Drops: true}, Listen: listen}, StatusPass},
		"public, rules unknown":   {auditFacts{Addrs: []netip.Addr{public}, Firewall: auditFirewall{Tool: "iptables", Drops: true}, Listen: listen}, StatusSkip},
		"no addresses":            {auditFacts{AddrsErr: errAuditNoSource}, StatusSkip},
	} {
		if result := auditIPv6Open(test.facts); result.Status != test.want {
			t.Errorf("%s = %+v", name, result)
		}
	}
	result := auditIPv6Open(auditFacts{Addrs: []netip.Addr{public}, Firewall: open, Listen: listen})
	if result.Summary != T("audit.net.ipv6_open", "2603:c020:4000::51", 2) || result.Evidence[1].Value != "tcp [*]:3000  docker-proxy\ntcp [::]:111  rpcbind" || result.Next != "sudo ip6tables -S INPUT" {
		t.Fatalf("result = %+v", result)
	}
}

// 방화벽이 막는다고 판정해도 docker-proxy가 모든 주소에 publish한 포트는 INPUT을 지나지 않는다. 민감 포트는 net.exposed가 판정한다.
func TestAuditDockerPublishedBypassesInput(t *testing.T) {
	listen := []listenSocket{
		{Proto: "tcp", Address: "0.0.0.0", Port: 3000, Process: "docker-proxy"},
		{Proto: "tcp", Address: "::", Port: 3000, Process: "docker-proxy"},
		{Proto: "tcp", Address: "0.0.0.0", Port: 80, Process: "docker-proxy"},
		{Proto: "tcp", Address: "127.0.0.1", Port: 8080, Process: "docker-proxy"},
		{Proto: "tcp", Address: "0.0.0.0", Port: 3306, Process: "docker-proxy"},
		{Proto: "tcp", Address: "0.0.0.0", Port: 443, Process: "nginx"},
	}
	facts := auditFacts{Listen: listen, Firewall: auditFirewall{Drops: true}}
	if got := auditDockerPublished(facts); got != T("audit.net.docker_published", "80, 3000") {
		t.Fatalf("published = %q", got)
	}
	if result := auditExposure(facts); !slices.Contains(result.Warnings, T("audit.net.docker_published", "80, 3000")) {
		t.Fatalf("exposure = %+v", result)
	}
	// 민감 포트가 없으면 docker publish만으로 net.exposed가 warn이다.
	facts.Listen = listen[:4]
	if result := auditExposure(facts); result.Status != StatusWarn || result.Summary != T("audit.net.docker_published", "80, 3000") {
		t.Fatalf("docker only = %+v", result)
	}
	// userland-proxy=false면 listen 목록에 포트가 없고 container의 publish만 있다.
	facts.Listen = nil
	facts.Containers = []auditContainer{{Name: "web", Published: []int{3000, 5432}}}
	if got := auditDockerPublished(facts); got != T("audit.net.docker_published", "3000, 5432") {
		t.Fatalf("no proxy = %q", got)
	}
	facts.Firewall.Drops = false
	if got := auditDockerPublished(facts); got != "" {
		t.Fatalf("open firewall = %q", got)
	}
}

func TestAuditPublishedPorts(t *testing.T) {
	var inspect auditAPIContainer
	data := `{"NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"},{"HostIp":"::","HostPort":"8080"}],` +
		`"5432/tcp":[{"HostIp":"","HostPort":"5432"}],"6379/tcp":[{"HostIp":"127.0.0.1","HostPort":"6379"}],"9000/tcp":null}}}`
	if err := json.Unmarshal([]byte(data), &inspect); err != nil {
		t.Fatal(err)
	}
	if got := auditPublishedPorts(inspect); !reflect.DeepEqual(got, []int{5432, 8080}) {
		t.Fatalf("ports = %v", got)
	}
}

func TestAuditSSHForwarding(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/etc/ssh/sshd_config", "GatewayPorts clientspecified\nPermitTunnel yes\n", 0o644)
	config, err := readSSHDConfig(root, "/etc/ssh/sshd_config")
	if err != nil {
		t.Fatal(err)
	}
	result := auditSSHForwarding(auditFacts{SSHD: config, SSHDPath: "/etc/ssh/sshd_config"})
	want := strings.Join([]string{
		"GatewayPorts clientspecified  /etc/ssh/sshd_config:1", auditNotePrefix + T("audit.ssh.advice_gateway"),
		"PermitTunnel yes  /etc/ssh/sshd_config:2", auditNotePrefix + T("audit.ssh.advice_tunnel"),
		"AllowTcpForwarding yes  " + T("audit.ssh.setting_default"),
	}, "\n")
	if result.Status != StatusWarn || result.Summary != T("audit.ssh.forwarding_bad", "GatewayPorts clientspecified, PermitTunnel yes") || result.Evidence[0].Value != want {
		t.Fatalf("result = %+v", result)
	}
	// AllowTcpForwarding local이면 ssh -R이 거부되어 GatewayPorts가 쓰이지 않는다.
	writeAuditFile(t, root, "/etc/ssh/sshd_config", "GatewayPorts yes\nAllowTcpForwarding local\n", 0o644)
	local, err := readSSHDConfig(root, "/etc/ssh/sshd_config")
	if err != nil {
		t.Fatal(err)
	}
	if result := auditSSHForwarding(auditFacts{SSHD: local, SSHDPath: "/etc/ssh/sshd_config"}); result.Status != StatusPass {
		t.Fatalf("local only = %+v", result)
	}
	clean, _ := readSSHDConfig(t.TempDir(), "/missing")
	if result := auditSSHForwarding(auditFacts{SSHD: clean, SSHDPath: "/etc/ssh/sshd_config"}); result.Status != StatusPass || result.Summary != T("audit.ssh.forwarding_ok", "no", "no") {
		t.Fatalf("default = %+v", result)
	}
}

func TestAuditContainerEscape(t *testing.T) {
	containers := []auditContainer{
		{Name: "web", Image: "nginx", Mounts: []auditContainerMount{{Source: "/srv/www", Destination: "/usr/share/nginx/html"}}},
		// node-exporter처럼 호스트 /를 읽기 전용으로 쓰는 것은 흔하다. host network도 그것만으로는 빠져나오지 못한다.
		{Name: "node-exporter", Image: "prom/node-exporter", Mounts: []auditContainerMount{{Source: "/", Destination: "/host"}}},
		{Name: "portainer", Image: "portainer/portainer-ce", Mounts: []auditContainerMount{{Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock", RW: true}}},
		{Name: "debug", Image: "ubuntu", Privileged: true, PidMode: "host", CapAdd: []string{"CAP_SYS_ADMIN", "NET_BIND_SERVICE"},
			Mounts: []auditContainerMount{{Source: "/", Destination: "/rootfs", RW: true}}},
	}
	result := auditContainerEscape(auditFacts{Containers: containers})
	if result.Status != StatusWarn || result.Summary != T("audit.ctr.escape_bad", 2) || result.Next != "docker inspect portainer" {
		t.Fatalf("result = %+v", result)
	}
	want := "portainer  portainer/portainer-ce\n" + auditNotePrefix + T("audit.ctr.risk_docker_sock", "/var/run/docker.sock", "/var/run/docker.sock") + "\n" +
		"debug  ubuntu\n" + auditNotePrefix + T("audit.ctr.risk_privileged") + "\n" + auditNotePrefix + T("audit.ctr.risk_host_pid") + "\n" +
		auditNotePrefix + T("audit.ctr.risk_cap", "SYS_ADMIN") + "\n" + auditNotePrefix + T("audit.ctr.risk_root_mount", "/rootfs")
	if result.Evidence[0].Value != want {
		t.Fatalf("evidence = %q", result.Evidence[0].Value)
	}
	for name, test := range map[string]struct {
		facts auditFacts
		want  Status
	}{
		"no docker":  {auditFacts{ContainersErr: fs.ErrNotExist}, StatusPass},
		"denied":     {auditFacts{ContainersErr: fs.ErrPermission}, StatusSkip},
		"no source":  {auditFacts{ContainersErr: errAuditNoSource}, StatusSkip},
		"clean only": {auditFacts{Containers: containers[:2]}, StatusPass},
	} {
		if result := auditContainerEscape(test.facts); result.Status != test.want {
			t.Errorf("%s = %+v", name, result)
		}
	}
}

func TestAuditPersistChanged(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	write := func(path string, at time.Time) {
		writeAuditFile(t, root, path, "x\n", 0o644)
		if err := os.Chtimes(filepath.Join(root, path), at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("/etc/cron.d/backdoor", now.Add(-2*time.Hour))
	write("/etc/profile", now.Add(-30*24*time.Hour))
	write("/etc/pam.d/sshd", now.Add(-3*time.Hour))
	// openssh-server 업그레이드가 .list를 고친 때와 같은 때 바뀌었다.
	write("/var/lib/dpkg/info/openssh-server.list", now.Add(-3*time.Hour+5*time.Minute))
	writeAuditFile(t, root, "/var/lib/dpkg/info/openssh-server.list", "/etc/pam.d/sshd\n", 0o644)
	if err := os.Chtimes(filepath.Join(root, "var/lib/dpkg/info/openssh-server.list"), now.Add(-3*time.Hour+5*time.Minute), now.Add(-3*time.Hour+5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	write("/home/alice/.bashrc", now.Add(-time.Hour))
	write("/home/svc/.bashrc", now.Add(-time.Hour))
	write("/root/.ssh/rc", now.Add(-24*time.Hour))
	if err := os.MkdirAll(filepath.Join(root, "etc/systemd/system/multi-user.target.wants"), 0o755); err != nil {
		t.Fatal(err)
	}
	// systemctl enable이 만든 symlink다. 가리키는 unit이 없어도 symlink 자신의 시각을 본다.
	if err := os.Symlink("/etc/systemd/system/miner.service", filepath.Join(root, "etc/systemd/system/multi-user.target.wants/miner.service")); err != nil {
		t.Fatal(err)
	}
	facts := auditFacts{Root: true, Now: now, Passwd: []auditPasswd{
		{Name: "root", UID: 0, Home: "/root", Shell: "/bin/bash"},
		{Name: "alice", UID: 1001, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "svc", UID: 998, Home: "/home/svc", Shell: "/usr/sbin/nologin"},
	}, Logins: auditLoginRecords{Sessions: []auditLogin{{User: "root", Line: "pts/0", Host: "203.0.113.7", Start: now.Add(-5 * time.Hour)}}}}
	collectAuditPersist(auditSources{root: root}, &facts)
	var paths []string
	for _, file := range facts.Persist.Files {
		paths = append(paths, file.Path)
	}
	slices.Sort(paths)
	want := []string{"/etc/cron.d/backdoor", "/etc/systemd/system/multi-user.target.wants/miner.service", "/home/alice/.bashrc", "/root/.ssh/rc"}
	if !reflect.DeepEqual(paths, want) || facts.Persist.Upgraded != 1 {
		t.Fatalf("paths = %q, upgraded = %d", paths, facts.Persist.Upgraded)
	}
	result := auditPersistChanged(facts)
	if result.Status != StatusWarn || result.Summary != T("audit.persist.changed_bad", 4) || !slices.Contains(result.Warnings, T("audit.persist.upgraded", 1)) {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Evidence[0].Value, "/etc/cron.d/backdoor\n"+auditDetailPrefix+T("audit.ssh.key_changed_at", auditLoginTime(now.Add(-2*time.Hour)))+"\n"+
		auditDetailPrefix+T("audit.ssh.key_login", "root", auditLoginTime(now.Add(-5*time.Hour)), "pts/0", "203.0.113.7")) {
		t.Fatalf("evidence = %q", result.Evidence[0].Value)
	}
	// os.Symlink로 만든 miner.service는 Chtimes가 symlink를 따라가 시각을 고칠 수 없어 실행한 날의 시각을 가진다.
	// 고정 시각에 30일을 더하면 그 날짜 전후 7일 동안 이 symlink가 최근 변경으로 잡히므로 실제 시각에서 30일 뒤로 본다.
	quiet := auditFacts{Now: time.Now().Add(30 * 24 * time.Hour)}
	collectAuditPersist(auditSources{root: root}, &quiet)
	if result := auditPersistChanged(quiet); result.Status != StatusPass || !slices.Contains(result.Warnings, T("audit.persist.not_root")) {
		t.Fatalf("quiet = %+v", result)
	}
}

// audit은 edc ctr, edc listen과 같은 순서로 Engine socket을 고른다. rootless Docker나 OrbStack처럼 context로 socket을 알리는
// host에서도 container를 점검한다.
func TestReadHostAuditContainersFollowsTheDockerSocketChoice(t *testing.T) {
	engine := ctrSocketFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/version":
			fmt.Fprint(w, `{"ApiVersion":"1.50","MinAPIVersion":"1.41"}`)
		case strings.HasSuffix(path, "/containers/json"):
			fmt.Fprint(w, `[{"Id":"aaa","Names":["/web"],"Image":"nginx:1"}]`)
		case strings.HasSuffix(path, "/containers/aaa/json"):
			fmt.Fprint(w, `{"Name":"/web","Config":{"Image":"nginx:1"},"HostConfig":{"Privileged":true},"Mounts":[{"Source":"/var/run/docker.sock","Destination":"/var/run/docker.sock","RW":true}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "unix://"+engine.socket)
	containers, err := readHostAuditContainers(context.Background())
	if err != nil || len(containers) != 1 || containers[0].Name != "web" || !containers[0].Privileged || len(containers[0].Mounts) != 1 {
		t.Fatalf("containers = %+v, %v", containers, err)
	}
	// 고를 수 없는 context는 Engine이 없는 host가 아니다. 이유를 돌려주어 audit이 skip에 적는다.
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "nope")
	if _, err := readHostAuditContainers(context.Background()); err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), `docker context "nope" does not exist`) {
		t.Fatalf("missing context error = %v", err)
	}
	// 고른 socket이 없으면 Engine이 없는 host다.
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/docker.sock")
	if _, err := readHostAuditContainers(context.Background()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no engine error = %v", err)
	}
}

const auditContainerdTestTasks = "/run/containerd/io.containerd.runtime.v2.task"

func auditContainerdFixture(t *testing.T, name string, change func(config map[string]any)) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "containerd", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if change == nil {
		return data
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	change(config)
	data, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// auditContainerdRun은 path(<task 디렉터리>/<namespace>/<id>)마다 config.json을 쓰고 containerd.escape를 판정한다.
func auditContainerdRun(t *testing.T, configs map[string][]byte) Result {
	t.Helper()
	root := t.TempDir()
	for path, data := range configs {
		writeAuditFile(t, root, path+"/config.json", string(data), 0o644)
	}
	var facts auditFacts
	collectAuditContainerd(auditSources{root: root}, &facts)
	return auditContainerdEscape(facts)
}

// 테스트 서버의 containerd에서 확보한 설정이다. risky는 --privileged, 호스트 /를 쓰기 가능하게 mount, pid:/proc/1/ns/pid로 띄웠다.
func TestAuditContainerdEscapeFixtures(t *testing.T) {
	risky, plain := auditContainerdFixture(t, "risky", nil), auditContainerdFixture(t, "plain", nil)
	result := auditContainerdRun(t, map[string][]byte{
		auditContainerdTestTasks + "/default/risky": risky,
		auditContainerdTestTasks + "/default/plain": plain,
		// moby는 docker.escape가 본다.
		auditContainerdTestTasks + "/moby/abc":                         risky,
		"/run/k3s/containerd/io.containerd.runtime.v2.task/k8s.io/k3s": risky,
	})
	if result.Status != StatusWarn || result.Summary != T("audit.ctr.escape_bad", 2) || result.Next != "ctr -n default containers info risky" || len(result.Warnings) != 0 {
		t.Fatalf("result = %+v", result)
	}
	notes := auditNotePrefix + T("audit.ctr.risk_privileged") + "\n" + auditNotePrefix + T("audit.ctr.risk_host_pid") + "\n" + auditNotePrefix + T("audit.ctr.risk_root_mount", "/host")
	if want := "default/risky\n" + notes + "\nk8s.io/k3s\n" + notes; result.Evidence[0].Value != want {
		t.Fatalf("evidence = %q", result.Evidence[0].Value)
	}
	result = auditContainerdRun(t, map[string][]byte{auditContainerdTestTasks + "/default/plain": plain, auditContainerdTestTasks + "/moby/abc": risky})
	if result.Status != StatusPass || result.Summary != T("audit.ctr.escape_ok", 1) {
		t.Fatalf("plain = %+v", result)
	}
}

func TestAuditContainerdEscapeSettings(t *testing.T) {
	setPID := func(path any) func(map[string]any) {
		return func(config map[string]any) {
			linux := config["linux"].(map[string]any)
			var namespaces []any
			for _, namespace := range linux["namespaces"].([]any) {
				if namespace.(map[string]any)["type"] == "pid" {
					if path == nil {
						continue
					}
					namespace = map[string]any{"type": "pid", "path": path}
				}
				namespaces = append(namespaces, namespace)
			}
			linux["namespaces"] = namespaces
		}
	}
	addMount := func(source, destination string, options ...string) func(map[string]any) {
		return func(config map[string]any) {
			config["mounts"] = append(config["mounts"].([]any), map[string]any{"type": "bind", "source": source, "destination": destination, "options": options})
		}
	}
	annotate := func(annotations map[string]any) func(map[string]any) {
		return func(config map[string]any) { config["annotations"] = annotations }
	}
	for name, test := range map[string]struct {
		fixture string
		change  func(map[string]any)
		status  Status
		want    string
	}{
		// pod의 container는 pause container의 PID namespace를 /proc/<pid>/ns/pid로 같이 쓴다. 호스트 PID가 아니다.
		"pod pid namespace": {"plain", setPID("/proc/4242/ns/pid"), StatusPass, T("audit.ctr.escape_ok", 1)},
		"no pid namespace":  {"plain", setPID(nil), StatusWarn, "default/c\n" + auditNotePrefix + T("audit.ctr.risk_host_pid")},
		"read-only root":    {"plain", addMount("/", "/host", "rbind", "ro"), StatusPass, T("audit.ctr.escape_ok", 1)},
		"containerd socket": {"plain", addMount(auditContainerdSocket, "/run/containerd/containerd.sock", "rbind", "rw"), StatusWarn,
			"default/c\n" + auditNotePrefix + T("audit.ctr.risk_docker_sock", auditContainerdSocket, "/run/containerd/containerd.sock")},
		"k3s containerd socket": {"plain", addMount("/run/k3s/containerd/containerd.sock", "/run/containerd/containerd.sock", "rbind", "rw"), StatusWarn,
			"default/c\n" + auditNotePrefix + T("audit.ctr.risk_docker_sock", "/run/k3s/containerd/containerd.sock", "/run/containerd/containerd.sock")},
		"sandbox": {"risky", annotate(map[string]any{"io.kubernetes.cri.container-type": "sandbox"}), StatusPass, T("audit.ctr.escape_ok", 0)},
		"kubernetes": {"plain", func(config map[string]any) {
			setPID(nil)(config)
			annotate(map[string]any{"io.kubernetes.cri.container-type": "container", "io.kubernetes.cri.container-name": "app",
				"io.kubernetes.cri.sandbox-namespace": "prod", "io.kubernetes.cri.sandbox-name": "web-0", "io.kubernetes.cri.image-name": "nginx:1"})(config)
		}, StatusWarn, "prod/web-0/app  nginx:1\n" + auditNotePrefix + T("audit.ctr.risk_host_pid")},
		"added capability": {"plain", func(config map[string]any) {
			capabilities := config["process"].(map[string]any)["capabilities"].(map[string]any)
			capabilities["effective"] = append(capabilities["effective"].([]any), "CAP_SYS_PTRACE")
		}, StatusWarn, "default/c\n" + auditNotePrefix + T("audit.ctr.risk_cap", "SYS_PTRACE")},
	} {
		result := auditContainerdRun(t, map[string][]byte{auditContainerdTestTasks + "/default/c": auditContainerdFixture(t, test.fixture, test.change)})
		got := result.Summary
		if test.status == StatusWarn && len(result.Evidence) == 1 {
			got = result.Evidence[0].Value
		}
		if result.Status != test.status || got != test.want {
			t.Errorf("%s = %+v", name, result)
		}
	}
}

func TestAuditContainerdEscapeFailures(t *testing.T) {
	plain := auditContainerdFixture(t, "plain", nil)
	broken := []byte(`{"process":`)
	result := auditContainerdRun(t, map[string][]byte{auditContainerdTestTasks + "/default/broken": broken, auditContainerdTestTasks + "/default/plain": plain})
	if result.Status != StatusPass || result.Summary != T("audit.ctr.escape_ok", 1) || !slices.Equal(result.Warnings, []string{T("audit.ctr.containerd_unreadable", 1)}) {
		t.Fatalf("broken and plain = %+v", result)
	}
	result = auditContainerdRun(t, map[string][]byte{auditContainerdTestTasks + "/default/broken": broken})
	if result.Status != StatusSkip || result.Summary != T("audit.ctr.containerd_unreadable", 1) {
		t.Fatalf("broken only = %+v", result)
	}
	if result := auditContainerdRun(t, nil); result.Status != StatusPass || result.Summary != T("audit.ctr.containerd_none") {
		t.Fatalf("no containerd = %+v", result)
	}

	// ctrJSONLimit보다 큰 설정은 읽지 않는다.
	root := t.TempDir()
	large := filepath.Join(root, auditContainerdTestTasks, "default", "large", "config.json")
	writeAuditFile(t, root, auditContainerdTestTasks+"/default/large/config.json", "", 0o644)
	if err := os.Truncate(large, ctrJSONLimit+1); err != nil {
		t.Fatal(err)
	}
	// 나열한 뒤에 끝난 container는 config.json이 없다.
	if err := os.MkdirAll(filepath.Join(root, auditContainerdTestTasks, "default", "ended"), 0o755); err != nil {
		t.Fatal(err)
	}
	var facts auditFacts
	collectAuditContainerd(auditSources{root: root}, &facts)
	if result := auditContainerdEscape(facts); result.Status != StatusSkip || facts.Containerd.Unreadable != 1 || result.Summary != T("audit.ctr.containerd_unreadable", 1) {
		t.Fatalf("large = %+v, %+v", result, facts.Containerd)
	}
	if err := os.Remove(large); err != nil {
		t.Fatal(err)
	}
	facts = auditFacts{}
	collectAuditContainerd(auditSources{root: root}, &facts)
	if result := auditContainerdEscape(facts); result.Status != StatusPass || result.Summary != T("audit.ctr.escape_ok", 0) || len(result.Warnings) != 0 {
		t.Fatalf("ended = %+v", result)
	}

	if os.Geteuid() == 0 {
		t.Skip("root는 권한이 없는 디렉터리도 읽는다")
	}
	// 실제 task 디렉터리는 0711이라 root가 아니면 나열하지 못한다. 나열하지 못한 것을 컨테이너가 없다고 보지 않는다.
	tasks := filepath.Join(root, auditContainerdTestTasks)
	if err := os.Chmod(tasks, 0o311); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tasks, 0o755) })
	facts = auditFacts{}
	collectAuditContainerd(auditSources{root: root}, &facts)
	if result := auditContainerdEscape(facts); result.Status != StatusSkip || result.Summary != T("audit.skip.needs_root", auditContainerdTestTasks) {
		t.Fatalf("denied = %+v", result)
	}
}

func TestAuditContainerdEscapeLimitsEvidence(t *testing.T) {
	risky := auditContainerdFixture(t, "risky", nil)
	configs := map[string][]byte{}
	for index := range 12 {
		configs[fmt.Sprintf("%s/default/c%02d", auditContainerdTestTasks, index)] = risky
	}
	result := auditContainerdRun(t, configs)
	lines := strings.Split(result.Evidence[0].Value, "\n")
	heads := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.HasPrefix(line, auditNotePrefix) })
	if result.Status != StatusWarn || result.Summary != T("audit.ctr.escape_bad", 12) || len(heads) != 11 || heads[9] != "default/c09" || heads[10] != "+2" {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditContainerdEscapeNextNamesTheK3sSocket(t *testing.T) {
	risky := auditContainerdFixture(t, "risky", nil)
	result := auditContainerdRun(t, map[string][]byte{"/run/k3s/containerd/io.containerd.runtime.v2.task/k8s.io/k3s": risky})
	if result.Next != "ctr --address /run/k3s/containerd/containerd.sock -n k8s.io containers info k3s" {
		t.Fatalf("next = %q", result.Next)
	}
	result = auditContainerdRun(t, map[string][]byte{auditContainerdTestTasks + "/default/risky": risky})
	if result.Next != "ctr -n default containers info risky" {
		t.Fatalf("next = %q", result.Next)
	}
}

func TestAuditContainerdEscapeComparesPIDNamespaces(t *testing.T) {
	root := t.TempDir()
	for path, target := range map[string]string{"/proc/812/ns/pid": auditHostPIDNamespace, "/proc/4242/ns/pid": "pid:[4026532999]"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	sources := auditSources{root: root}
	for path, want := range map[string]bool{
		"/proc/1/ns/pid": true,
		// 1번이 아닌 호스트 process의 namespace도 호스트 PID namespace다.
		"/proc/812/ns/pid":  true,
		"/proc/4242/ns/pid": false,
		"/proc/9999/ns/pid": false,
		"":                  false,
	} {
		if got := auditOCIHostPID(sources, path); got != want {
			t.Errorf("auditOCIHostPID(%q) = %t, want %t", path, got, want)
		}
	}
	// 링크를 읽지 못하면 /proc/1/ns/pid만 호스트로 본다.
	unreadable := auditSources{root: t.TempDir()}
	if auditOCIHostPID(unreadable, "/proc/812/ns/pid") {
		t.Fatal("judged an unreadable namespace as the host namespace")
	}

	// config.json을 읽어 판정하는 경로도 같은 비교를 쓴다.
	setPID := func(path string) func(map[string]any) {
		return func(config map[string]any) {
			for _, namespace := range config["linux"].(map[string]any)["namespaces"].([]any) {
				if namespace := namespace.(map[string]any); namespace["type"] == "pid" {
					namespace["path"] = path
				}
			}
		}
	}
	writeAuditFile(t, root, auditContainerdTestTasks+"/default/host/config.json", string(auditContainerdFixture(t, "plain", setPID("/proc/812/ns/pid"))), 0o644)
	writeAuditFile(t, root, auditContainerdTestTasks+"/default/pod/config.json", string(auditContainerdFixture(t, "plain", setPID("/proc/4242/ns/pid"))), 0o644)
	var facts auditFacts
	collectAuditContainerd(sources, &facts)
	result := auditContainerdEscape(facts)
	if want := "default/host\n" + auditNotePrefix + T("audit.ctr.risk_host_pid"); result.Status != StatusWarn || result.Summary != T("audit.ctr.escape_bad", 1) || len(result.Evidence) != 1 || result.Evidence[0].Value != want {
		t.Fatalf("result = %+v", result)
	}
}
