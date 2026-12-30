package edc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var checkTestPolicy = newCheckPolicy(checkConfig{}, "")

func TestCheckServicesFailsOnFailedUnitsAndWarnsOnChangingOnes(t *testing.T) {
	facts := checkFacts{Services: []svcListItem{
		{Unit: "nginx.service", LoadState: "loaded", ActiveState: "failed", SubState: "failed"},
		{Unit: "app.service", LoadState: "loaded", ActiveState: "activating", SubState: "auto-restart"},
		{Unit: "sshd.service", LoadState: "loaded", ActiveState: "active", SubState: "running"},
	}}
	result := checkServices(facts, checkTestPolicy)
	if result.Status != StatusFail || !strings.Contains(result.Summary, "nginx.service") || !strings.Contains(result.Summary, "app.service") {
		t.Fatalf("result = %+v", result)
	}
	if result.Next != "edc svc nginx.service" || result.Error == nil {
		t.Fatalf("next = %q, error = %+v", result.Next, result.Error)
	}

	facts.Services = facts.Services[1:]
	if result := checkServices(facts, checkTestPolicy); result.Status != StatusWarn || result.Next != "edc svc app.service" {
		t.Fatalf("changing unit = %+v", result)
	}
	facts.Services = facts.Services[1:]
	if result := checkServices(facts, checkTestPolicy); result.Status != StatusPass || result.Next != "" {
		t.Fatalf("healthy units = %+v", result)
	}
}

func TestCheckServicesPutsTransientUnitsLast(t *testing.T) {
	failed := func(unit string) svcListItem {
		return svcListItem{Unit: unit, LoadState: "loaded", ActiveState: "failed", SubState: "failed"}
	}
	facts := checkFacts{Services: []svcListItem{
		failed("run-p3070101-i158231388.service"),
		failed("systemd-networkd-wait-online.service"),
		failed("run-r0a1b2c3d4e5f6a7b.service"),
		failed("nginx.service"),
	}}
	result := checkServices(facts, checkTestPolicy)
	want := T("check.service.failed", 4, "systemd-networkd-wait-online.service, nginx.service, run-p3070101-i158231388.service, run-r0a1b2c3d4e5f6a7b.service")
	if result.Summary != want || result.Next != "edc svc systemd-networkd-wait-online.service" {
		t.Fatalf("summary = %q, next = %q", result.Summary, result.Next)
	}
	// 이름이 run-로 시작해도 systemd-run의 이름 모양이 아니면 일회성 unit으로 보지 않는다.
	for _, unit := range []string{"run-parts.service", "run-user-1000.mount", "run-r.service", "run-p12.service", "runner.service"} {
		if checkTransientUnit(unit) {
			t.Errorf("%s is not a systemd-run unit", unit)
		}
	}
	facts.Services = []svcListItem{facts.Services[0], facts.Services[2]}
	if result := checkServices(facts, checkTestPolicy); result.Next != "edc svc run-p3070101-i158231388.service" {
		t.Fatalf("only transient units: next = %q", result.Next)
	}
}

func TestCheckServicesSkipsWithoutSystemd(t *testing.T) {
	if result := checkServices(checkFacts{ServicesErr: errSvcNoSystemd}, checkTestPolicy); result.Status != StatusSkip {
		t.Fatalf("no systemd = %+v", result)
	}
	if result := checkServices(checkFacts{ServicesErr: errors.New("exit status 1")}, checkTestPolicy); result.Status != StatusSkip {
		t.Fatalf("systemctl error = %+v", result)
	}
}

func TestCheckProcessesGroupsZombiesByParent(t *testing.T) {
	facts := checkFacts{Processes: []checkProcess{
		{PID: 1, PPID: 0, Command: "systemd", State: "S"},
		{PID: 812, PPID: 1, Command: "python3", State: "S"},
		{PID: 900, PPID: 812, Command: "worker", State: "Z"},
		{PID: 901, PPID: 812, Command: "worker", State: "Z"},
		{PID: 950, PPID: 1, Command: "cron", State: "Z"},
	}}
	result := checkProcesses(facts)
	// next는 zombie를 가장 많이 남긴 부모를 연다.
	if result.Status != StatusWarn || result.Next != "edc proc 812" {
		t.Fatalf("result = %+v", result)
	}
	// 가장 많이 남긴 부모가 먼저 온다.
	if first, second := strings.Index(result.Summary, "python3(812) ×2"), strings.Index(result.Summary, "systemd(1) ×1"); first < 0 || second < first {
		t.Fatalf("summary = %q", result.Summary)
	}

	facts.Processes = append(facts.Processes[:2], checkProcess{PID: 77, PPID: 1, Command: "dd", State: "D"})
	if result := checkProcesses(facts); result.Status != StatusWarn || !strings.Contains(result.Summary, "dd(77)") || result.Next != "edc proc 77" {
		t.Fatalf("blocked process = %+v", result)
	}
	// D 상태가 여럿이면 요약에서 먼저 적는 process를 연다.
	facts.Processes = append(facts.Processes, checkProcess{PID: 78, PPID: 1, Command: "gm", State: "D"})
	if result := checkProcesses(facts); !strings.Contains(result.Summary, "dd(77), gm(78)") || result.Next != "edc proc 77" {
		t.Fatalf("blocked processes = %+v", result)
	}
	// zombie와 D 상태가 함께 있으면 요약에서 먼저 적는 zombie의 부모를 연다.
	facts.Processes = append(facts.Processes, checkProcess{PID: 950, PPID: 812, Command: "worker", State: "Z"})
	if result := checkProcesses(facts); result.Next != "edc proc 812" {
		t.Fatalf("zombie and blocked process = %+v", result)
	}
	if result := checkProcesses(checkFacts{Processes: facts.Processes[:2]}); result.Status != StatusPass {
		t.Fatalf("healthy processes = %+v", result)
	}
}

func TestCheckMemoryUsesAvailableShare(t *testing.T) {
	for _, test := range []struct {
		available uint64
		want      Status
	}{{11, StatusPass}, {10, StatusPass}, {9, StatusWarn}, {5, StatusWarn}, {4, StatusFail}} {
		facts := checkFacts{Memory: infoMemory{Total: 100 << 20, Available: test.available << 20}}
		if result := checkMemory(facts, checkTestPolicy); result.Status != test.want {
			t.Errorf("available %d%% = %s, want %s", test.available, result.Status, test.want)
		}
	}
	if result := checkMemory(checkFacts{MemoryErr: fs.ErrPermission}, checkTestPolicy); result.Status != StatusSkip {
		t.Fatalf("unreadable meminfo = %+v", result)
	}
}

func TestCheckMemoryOpensTheLargestProcess(t *testing.T) {
	low := infoMemory{Total: 100 << 20, Available: 4 << 20}
	facts := checkFacts{Memory: low, Processes: []checkProcess{
		{PID: 1, Command: "systemd", RSS: 8 << 20},
		{PID: 40, Command: "java", RSS: 60 << 20},
		{PID: 41, Command: "kthreadd"},
		{PID: 52, Command: "postgres", RSS: 20 << 20},
		{PID: 60, Command: "sshd", RSS: 4 << 20},
	}}
	result := checkMemory(facts, checkTestPolicy)
	if result.Status != StatusFail || result.Next != "edc proc 40" {
		t.Fatalf("result = %+v", result)
	}
	// 근거는 많이 쓰는 순서로 몇 개만 적고, memory가 없는 kernel thread는 뺀다.
	if len(result.Evidence) != 1 || result.Evidence[0].Value != "java(40)  60.0 MB\npostgres(52)  20.0 MB\nsystemd(1)  8.0 MB" {
		t.Fatalf("evidence = %+v", result.Evidence)
	}
	// process 목록을 읽지 못했으면 근거 없이 edc top으로 보낸다.
	if result := checkMemory(checkFacts{Memory: low}, checkTestPolicy); result.Next != "edc top" || len(result.Evidence) != 0 {
		t.Fatalf("no process list = %+v", result)
	}
	facts.Memory.Available = 50 << 20
	if result := checkMemory(facts, checkTestPolicy); result.Status != StatusPass || result.Next != "" || len(result.Evidence) != 0 {
		t.Fatalf("enough memory = %+v", result)
	}
	// macOS는 pressure 단계로 판정해도 같은 process를 연다.
	facts.MemoryPressure = topMemoryPressureWarn
	if result := checkMemory(facts, checkTestPolicy); result.Status != StatusWarn || result.Next != "edc proc 40" || len(result.Evidence) != 1 {
		t.Fatalf("memory pressure = %+v", result)
	}
}

func TestCheckDisksFollowsTheInfoLimits(t *testing.T) {
	for _, test := range []struct {
		percent float64
		want    Status
	}{{89, StatusPass}, {90, StatusWarn}, {95, StatusFail}} {
		facts := checkFacts{Disks: []checkDisk{{Mount: "/var", FSType: "ext4", Percent: test.percent}}}
		if result := checkDisks(facts, checkTestPolicy); result.Status != test.want {
			t.Errorf("usage %.0f%% = %s, want %s", test.percent, result.Status, test.want)
		}
	}
	facts := checkFacts{Disks: []checkDisk{
		{Mount: "/", FSType: "ext4", Percent: 40, InodesUsed: 96, InodesTotal: 100},
		{Mount: "/var", FSType: "ext4", Percent: 96},
	}}
	if result := checkDisks(facts, checkTestPolicy); result.Status != StatusFail || result.Next != "edc du /var" || !strings.Contains(result.Summary, "/ inodes 96%") {
		t.Fatalf("inode and usage = %+v", result)
	}
}

func TestCheckDisksWarnsOnReadOnlyMountsExceptImages(t *testing.T) {
	facts := checkFacts{Disks: []checkDisk{{Mount: "/media/cd", FSType: "iso9660", Percent: 100, ReadOnly: true}}}
	if result := checkDisks(facts, checkTestPolicy); result.Status != StatusPass {
		t.Fatalf("image file system = %+v", result)
	}
	facts.Disks = []checkDisk{{Mount: "/data", FSType: "xfs", Percent: 10, ReadOnly: true}}
	if result := checkDisks(facts, checkTestPolicy); result.Status != StatusWarn || !strings.Contains(result.Summary, "/data") {
		t.Fatalf("read-only data mount = %+v", result)
	}
}

func TestCheckKernelUsesTheEventsLevels(t *testing.T) {
	at := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	facts := checkFacts{Kernel: eventsFacts{KernelSource: "journal", Signals: []eventsSignal{
		{Kind: eventsSegfault, Time: at, Brief: "app segfault"},
		{Kind: eventsLink, Time: at, Brief: "eth0 down"},
	}}}
	result := checkKernel(facts)
	if result.Status != StatusWarn || strings.Contains(result.Summary, eventsLink) || result.Next != "edc events --since 1h" {
		t.Fatalf("segfault only = %+v", result)
	}
	facts.Kernel.Signals = append(facts.Kernel.Signals, eventsSignal{Kind: eventsOOM, Time: at, Brief: "killed java"})
	if result := checkKernel(facts); result.Status != StatusFail || !strings.Contains(result.Summary, "oom ×1") {
		t.Fatalf("oom = %+v", result)
	}
	facts.Kernel.Signals = []eventsSignal{{Kind: eventsOops, Time: at, Brief: "WARNING"}}
	if result := checkKernel(facts); result.Status != StatusWarn {
		t.Fatalf("kernel warning = %+v", result)
	}
	facts.Kernel.Signals[0].Failed = true
	if result := checkKernel(facts); result.Status != StatusFail {
		t.Fatalf("oops = %+v", result)
	}
	if result := checkKernel(checkFacts{Kernel: eventsFacts{KernelErr: fs.ErrPermission}}); result.Status != StatusSkip {
		t.Fatalf("unreadable kernel log = %+v", result)
	}
}

func TestCheckTimeWarnsWhenUnsynced(t *testing.T) {
	if result := checkTime(checkFacts{Clock: &infoClock{Synced: false}}); result.Status != StatusWarn {
		t.Fatalf("unsynced = %+v", result)
	}
	if result := checkTime(checkFacts{Clock: &infoClock{Synced: true}}); result.Status != StatusPass {
		t.Fatalf("synced = %+v", result)
	}
	if result := checkTime(checkFacts{}); result.Status != StatusSkip {
		t.Fatalf("unknown clock = %+v", result)
	}
}

func TestCheckNetworkDoesNotFailOnAnUnreadableRouteTable(t *testing.T) {
	dns := infoDNS{Config: resolvConfig{Nameservers: []string{"10.0.0.2"}}}
	if result := checkNetworkResult(checkFacts{Network: checkNetwork{RouteErr: fs.ErrPermission, DNS: dns}}, checkTestPolicy); result.Status != StatusPass {
		t.Fatalf("unreadable route = %+v", result)
	}
	if result := checkNetworkResult(checkFacts{Network: checkNetwork{DNS: dns}}, checkTestPolicy); result.Status != StatusFail || result.Next != "ip route" {
		t.Fatalf("no route = %+v", result)
	}
	route := "10.0.0.1 dev eth0"
	if result := checkNetworkResult(checkFacts{Network: checkNetwork{Route: route, DNS: infoDNS{Err: fs.ErrNotExist}}}, checkTestPolicy); result.Status != StatusWarn {
		t.Fatalf("no resolv.conf = %+v", result)
	}
	if result := checkNetworkResult(checkFacts{Network: checkNetwork{Route: route}}, checkTestPolicy); result.Status != StatusWarn {
		t.Fatalf("no nameserver = %+v", result)
	}
	for _, test := range []struct {
		percent float64
		want    Status
	}{{79, StatusPass}, {80, StatusWarn}, {90, StatusFail}} {
		network := checkNetwork{Route: route, DNS: dns, Conntrack: test.percent, ConntrackOK: true}
		if result := checkNetworkResult(checkFacts{Network: network}, checkTestPolicy); result.Status != test.want {
			t.Errorf("conntrack %.0f%% = %s, want %s", test.percent, result.Status, test.want)
		}
		network = checkNetwork{Route: route, DNS: dns, TCPMemory: test.percent, TCPMemoryOK: true}
		if result := checkNetworkResult(checkFacts{Network: network}, checkTestPolicy); result.Status != test.want {
			t.Errorf("tcp memory %.0f%% = %s, want %s", test.percent, result.Status, test.want)
		}
	}
}

func TestCheckContainers(t *testing.T) {
	if result := checkContainers(checkFacts{ContainersErr: errCtrNoDocker}, checkTestPolicy); result.Status != StatusSkip {
		t.Fatalf("no docker = %+v", result)
	}
	denied := errors.New("dial unix /var/run/docker.sock: connect: permission denied")
	if result := checkContainers(checkFacts{ContainersErr: denied}, checkTestPolicy); result.Status != StatusSkip {
		t.Fatalf("no docker access = %+v", result)
	}
	refused := errors.New("dial unix /var/run/docker.sock: connect: connection refused")
	if result := checkContainers(checkFacts{ContainersErr: refused}, checkTestPolicy); result.Status != StatusWarn || result.Next != "edc svc docker" {
		t.Fatalf("docker down = %+v", result)
	}
	facts := checkFacts{Containers: []ctrListItem{
		{Name: "web", Status: "running", Health: "unhealthy", State: "running (unhealthy)"},
		{Name: "job", Status: "exited", ExitCode: 1, State: "exited (1)", RestartPolicy: "always"},
	}}
	if result := checkContainers(facts, checkTestPolicy); result.Status != StatusFail || result.Next != "edc ctr job" || !strings.Contains(result.Summary, "web") {
		t.Fatalf("failed container = %+v", result)
	}
	facts.Containers = facts.Containers[:1]
	if result := checkContainers(facts, checkTestPolicy); result.Status != StatusWarn || result.Next != "edc ctr web" {
		t.Fatalf("unhealthy container = %+v", result)
	}
	if result := checkContainers(checkFacts{}, checkTestPolicy); result.Status != StatusPass {
		t.Fatalf("no containers = %+v", result)
	}
}

func TestCheckFileHandles(t *testing.T) {
	for _, test := range []struct {
		used uint64
		want Status
	}{{79, StatusPass}, {80, StatusWarn}, {90, StatusFail}} {
		if result := checkFileHandles(checkFacts{FileHandles: &infoFileHandles{Used: test.used, Max: 100}}, checkTestPolicy); result.Status != test.want {
			t.Errorf("file handles %d%% = %s, want %s", test.used, result.Status, test.want)
		}
	}
	unlimited := &infoFileHandles{Used: 3332, Max: 1<<63 - 1}
	if result := checkFileHandles(checkFacts{FileHandles: unlimited}, checkTestPolicy); result.Status != StatusPass || strings.Contains(result.Summary, "9223372036854775807") {
		t.Fatalf("unlimited file-max = %+v", result)
	}
	if result := checkFileHandles(checkFacts{}, checkTestPolicy); result.Status != StatusSkip {
		t.Fatalf("unparsed file-nr = %+v", result)
	}
}

func TestCheckLoadJudgesTheLowerOfTheOneAndFiveMinuteAverages(t *testing.T) {
	for _, test := range []struct {
		name     string
		averages [3]float64
		want     Status
	}{
		{"below the core count", [3]float64{8, 8, 8}, StatusPass},
		{"above the core count", [3]float64{18.35, 18.77, 36.86}, StatusWarn},
		{"two times the core count", [3]float64{40, 32, 20}, StatusFail},
		// 방금 시작한 빌드는 1분 평균만 높다.
		{"a short burst", [3]float64{40, 10, 5}, StatusPass},
		// 일이 끝나면 1분 평균이 먼저 내려간다.
		{"a load that ended", [3]float64{3, 40, 40}, StatusPass},
	} {
		result := checkLoadResult(checkFacts{Load: checkLoad{Averages: test.averages, Cores: 16}})
		if result.Status != test.want || (test.want != StatusPass) != (result.Next == "edc top") {
			t.Errorf("%s = %+v, want %s", test.name, result, test.want)
		}
	}
	result := checkLoadResult(checkFacts{Load: checkLoad{Averages: [3]float64{18.35, 18.77, 36.86}, Cores: 16}})
	if result.Summary != "load 18.35 18.77 36.86 on 16 cores (1.1 per core)" || result.Metrics["load5"] != 18.77 || result.Metrics["cores"] != 16 {
		t.Fatalf("summary = %q, metrics = %v", result.Summary, result.Metrics)
	}
	if result := checkLoadResult(checkFacts{LoadErr: errors.New("no sysctl")}); result.Status != StatusSkip {
		t.Fatalf("unreadable load = %+v", result)
	}
}

func TestParseCheckCores(t *testing.T) {
	// offline core는 줄이 없어 번호가 건너뛴다.
	if cores, err := parseCheckCores("cpu  9 0 9 9\ncpu0 3 0 3 3\ncpu1 3 0 3 3\ncpu12 3 0 3 3\nintr 5\nprocs_running 2\n"); err != nil || cores != 3 {
		t.Fatalf("cores = %d, err = %v", cores, err)
	}
	if _, err := parseCheckCores("cpu  9 0 9 9\nintr 5\n"); err == nil {
		t.Fatal("a stat file without cores must be an error")
	}
}

func TestParseCheckLoad(t *testing.T) {
	if averages, err := parseCheckLoad("0.52 12.58 40.59 2/1234 5678\n"); err != nil || averages != [3]float64{0.52, 12.58, 40.59} {
		t.Fatalf("loadavg = %v, %v", averages, err)
	}
	for _, text := range []string{"", "0.52 0.58", "a b c"} {
		if _, err := parseCheckLoad(text); err == nil {
			t.Errorf("%q must not parse", text)
		}
	}
}

func TestCheckReboot(t *testing.T) {
	if result := checkRebootResult(checkFacts{Reboot: checkReboot{Flag: true, Packages: []string{"linux-image-6.8.0-50"}}}); result.Status != StatusWarn || !strings.Contains(result.Summary, "linux-image") {
		t.Fatalf("reboot flag = %+v", result)
	}
	newer := checkReboot{Running: "6.8.0-45-generic", Kernels: []string{"6.8.0-45-generic", "6.8.0-50-generic"}}
	if result := checkRebootResult(checkFacts{Reboot: newer}); result.Status != StatusWarn {
		t.Fatalf("newer kernel = %+v", result)
	}
	newer.Kernels = newer.Kernels[:1]
	if result := checkRebootResult(checkFacts{Reboot: newer}); result.Status != StatusPass {
		t.Fatalf("newest kernel = %+v", result)
	}
	if result := checkRebootResult(checkFacts{Reboot: checkReboot{Running: "custom"}}); result.Status != StatusPass {
		t.Fatalf("custom kernel = %+v", result)
	}
}

func TestCollectCheckFactsReadsEverySourceInOrder(t *testing.T) {
	sources := checkSources{
		services:  func(context.Context) ([]svcListItem, error) { return nil, errSvcNoSystemd },
		processes: func() ([]checkProcess, error) { return []checkProcess{{PID: 1, Command: "init", State: "S"}}, nil },
		load:      func() (checkLoad, error) { return checkLoad{Averages: [3]float64{1, 1, 1}, Cores: 4}, nil },
		memory:    func() (infoMemory, error) { return infoMemory{Total: 100, Available: 50}, nil },
		disks:     func() ([]checkDisk, error) { return nil, nil },
		kernel: func(_ context.Context, since time.Duration) eventsFacts {
			if since != checkKernelWindow {
				t.Errorf("kernel window = %s", since)
			}
			return eventsFacts{KernelSource: "journal"}
		},
		clock:       func() *infoClock { return &infoClock{Synced: true} },
		network:     func(context.Context) checkNetwork { return checkNetwork{Route: "10.0.0.1 dev eth0"} },
		containers:  func(context.Context) ([]ctrListItem, error) { return nil, errCtrNoDocker },
		fileHandles: func() (*infoFileHandles, error) { return &infoFileHandles{Used: 1, Max: 100}, nil },
		reboot:      func() checkReboot { return checkReboot{} },
		updates:     func(context.Context) checkUpdates { return checkUpdates{Total: 11} },
		storage:     func(context.Context) checkStorage { return checkStorage{DevicesErr: errCheckNoSmartctl} },
		certs:       func([]string) checkCerts { return checkCerts{} },
	}
	results := evaluateCheck(collectCheckFacts(context.Background(), sources, nil), checkTestPolicy)
	want := []string{"service", "process", "load", "memory", "disk", "storage", "cert", "kernel", "time", "network", "container", "filehandles", "reboot", "updates"}
	if len(results) != len(want) {
		t.Fatalf("results = %d", len(results))
	}
	for index, id := range want {
		if results[index].Probe != "check."+id {
			t.Errorf("result %d = %s, want check.%s", index, results[index].Probe, id)
		}
	}
	if code := exitCode(results); code != 0 {
		t.Fatalf("exit code = %d; a warning (no nameserver) must not fail the run", code)
	}
}

func TestCheckPolicyAcceptsNamedItemsAndKeepsThem(t *testing.T) {
	policy := newCheckPolicy(checkConfig{
		AcceptUnits: []string{"systemd-networkd-wait-online.service"}, AcceptContainers: []string{"job-*"}, AcceptMounts: []string{"/media/*"},
	}, "")
	services := checkFacts{Services: []svcListItem{{Unit: "systemd-networkd-wait-online.service", LoadState: "loaded", ActiveState: "failed"}}}
	result := checkServices(services, policy)
	if result.Status != StatusPass || !strings.Contains(result.Summary, "(accepted 1)") {
		t.Fatalf("accepted unit = %+v", result)
	}
	if names, _ := result.Metrics["accepted"].([]string); len(names) != 1 || names[0] != "systemd-networkd-wait-online.service" {
		t.Fatalf("accepted metrics = %#v", result.Metrics)
	}
	containers := checkFacts{Containers: []ctrListItem{
		{Name: "job-nightly", Status: "exited", ExitCode: 1, State: "exited (1)", RestartPolicy: "unless-stopped"},
		{Name: "web", Status: "exited", ExitCode: 1, State: "exited (1)", RestartPolicy: "unless-stopped"},
	}}
	if result := checkContainers(containers, policy); result.Status != StatusFail || strings.Contains(result.Summary, "job-nightly") || !strings.Contains(result.Summary, "(accepted 1)") {
		t.Fatalf("accepted container = %+v", result)
	}
	disks := checkFacts{Disks: []checkDisk{{Mount: "/media/backup", FSType: "ext4", Percent: 99}, {Mount: "/", FSType: "ext4", Percent: 40}}}
	if result := checkDisks(disks, policy); result.Status != StatusPass || !strings.Contains(result.Summary, "(accepted 1)") {
		t.Fatalf("accepted mount = %+v", result)
	}
}

func TestCheckPolicyRequiresUnits(t *testing.T) {
	policy := newCheckPolicy(checkConfig{RequireUnits: []string{"nginx.service", "sshd.service"}}, "")
	facts := checkFacts{Services: []svcListItem{{Unit: "sshd.service", LoadState: "loaded", ActiveState: "active", SubState: "running"}}}
	result := checkServices(facts, policy)
	if result.Status != StatusFail || !strings.Contains(result.Summary, "nginx.service") || strings.Contains(result.Summary, "sshd.service") || result.Next != "edc svc nginx.service" {
		t.Fatalf("missing required unit = %+v", result)
	}
	// 시작하는 중인 필수 unit은 상태가 바뀌는 중이라는 경고 하나만 낸다.
	facts.Services = append(facts.Services, svcListItem{Unit: "nginx.service", LoadState: "loaded", ActiveState: "activating", SubState: "start"})
	if result := checkServices(facts, policy); result.Status != StatusWarn {
		t.Fatalf("starting required unit = %+v", result)
	}
}

func TestCheckPolicyLimitsAndWholeCheckAccept(t *testing.T) {
	policy := newCheckPolicy(checkConfig{Limits: checkLimitsConfig{Disk: []float64{80, 90}, MemoryAvailable: []float64{20, 10}, Usage: []float64{50, 60}}}, "")
	if result := checkDisks(checkFacts{Disks: []checkDisk{{Mount: "/", FSType: "ext4", Percent: 85}}}, policy); result.Status != StatusWarn {
		t.Fatalf("disk limit = %+v", result)
	}
	if result := checkMemory(checkFacts{Memory: infoMemory{Total: 100, Available: 15}}, policy); result.Status != StatusWarn {
		t.Fatalf("memory limit = %+v", result)
	}
	if result := checkFileHandles(checkFacts{FileHandles: &infoFileHandles{Used: 60, Max: 100}}, policy); result.Status != StatusFail {
		t.Fatalf("usage limit = %+v", result)
	}

	accepted := evaluateCheck(checkFacts{Reboot: checkReboot{Flag: true}, ProcessesErr: fs.ErrPermission}, newCheckPolicy(checkConfig{Accept: []string{"reboot"}}, ""))
	var reboot Result
	for _, result := range accepted {
		if result.Probe == "check.reboot" {
			reboot = result
		}
	}
	if reboot.Probe != "check.reboot" || reboot.Status != StatusSkip || reboot.Metrics["accepted_status"] != StatusWarn || exitCode([]Result{reboot}) != 0 {
		t.Fatalf("accepted reboot = %+v", reboot)
	}
}

func TestCollectCheckFactsDoesNotWaitPastTheTimeout(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	sources := checkSources{
		services:  func(context.Context) ([]svcListItem, error) { return nil, errSvcNoSystemd },
		processes: func() ([]checkProcess, error) { return nil, nil },
		memory:    func() (infoMemory, error) { return infoMemory{Total: 100, Available: 50}, nil },
		// df는 ctx를 받지 않는다. 멈춘 NFS mount에서 돌아오지 않는 경우다.
		disks:       func() ([]checkDisk, error) { <-block; return nil, nil },
		kernel:      func(context.Context, time.Duration) eventsFacts { return eventsFacts{} },
		clock:       func() *infoClock { return &infoClock{Synced: true} },
		network:     func(context.Context) checkNetwork { return checkNetwork{} },
		containers:  func(context.Context) ([]ctrListItem, error) { return nil, errCtrNoDocker },
		fileHandles: func() (*infoFileHandles, error) { return nil, nil },
		reboot:      func() checkReboot { return checkReboot{} },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	facts := collectCheckFacts(ctx, sources, nil)
	if time.Since(started) > time.Second || len(facts.TimedOut) != 1 || facts.TimedOut[0] != "disk" {
		t.Fatalf("timed out = %v after %s", facts.TimedOut, time.Since(started))
	}
	for _, result := range evaluateCheck(facts, checkTestPolicy) {
		if result.Probe == "check.disk" && result.Status != StatusSkip {
			t.Fatalf("disk = %+v", result)
		}
		if result.Probe == "check.memory" && result.Status != StatusPass {
			t.Fatalf("a finished source lost its result: %+v", result)
		}
	}
}

func TestCheckDoesNotHideUnreadableSources(t *testing.T) {
	dns := infoDNS{Err: fs.ErrPermission}
	if result := checkNetworkResult(checkFacts{Network: checkNetwork{Route: "10.0.0.1 dev eth0", DNS: dns}}, checkTestPolicy); result.Status != StatusWarn {
		t.Fatalf("unreadable resolv.conf = %+v", result)
	}
	if result := checkRebootResult(checkFacts{Reboot: checkReboot{Err: fs.ErrPermission}}); result.Status != StatusSkip {
		t.Fatalf("unreadable reboot marker = %+v", result)
	}
}

func TestCheckProcessesWarnsAboutUnreadableProcesses(t *testing.T) {
	facts := checkFacts{Processes: []checkProcess{{PID: 1, Command: "systemd", State: "S"}}, ProcessesErr: checkPartialError{Unreadable: 12}}
	result := checkProcesses(facts)
	if result.Status != StatusPass || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "12") {
		t.Fatalf("partial scan = %+v", result)
	}
	if result := checkProcesses(checkFacts{ProcessesErr: fs.ErrPermission}); result.Status != StatusSkip {
		t.Fatalf("unreadable /proc = %+v", result)
	}
}

func TestCheckAcceptTurnsAFailIntoSkip(t *testing.T) {
	facts := checkFacts{Services: []svcListItem{{Unit: "nginx.service", LoadState: "loaded", ActiveState: "failed"}}}
	results := evaluateCheck(facts, newCheckPolicy(checkConfig{Accept: []string{"service"}}, ""))
	service := results[0]
	if service.Probe != "check.service" || service.Status != StatusSkip || service.Metrics["accepted_status"] != StatusFail || service.Error != nil || exitCode(results[:1]) != 0 {
		t.Fatalf("accepted fail = %+v", service)
	}
}

func TestCollectCheckFactsKeepsResultsThatArriveWithTheDeadline(t *testing.T) {
	// ctx가 이미 끝났어도 원천이 바로 답하면 그 결과를 써야 한다. select가 deadline을 먼저 고르는 경우를 여러 번 만든다.
	sources := checkTestSources()
	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		facts := collectCheckFacts(ctx, sources, nil)
		for _, id := range facts.TimedOut {
			if id == "memory" && facts.Memory.Total != 0 {
				t.Fatalf("memory arrived but was marked timed out")
			}
		}
		if facts.Memory.Total == 0 && !slices.Contains(facts.TimedOut, "memory") {
			t.Fatalf("memory is neither collected nor timed out")
		}
	}
}

func TestCheckContainersUseTheRestartPolicy(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	facts := checkFacts{Now: now, Containers: []ctrListItem{
		{Name: "agent", Status: "exited", ExitCode: 139, State: "exited (139)", RestartPolicy: "unless-stopped", FinishedAt: now.AddDate(0, -1, 0)},
		{Name: "old-test", Status: "exited", ExitCode: 137, State: "exited (137)", RestartPolicy: "no", FinishedAt: now.AddDate(0, 0, -13)},
		{Name: "fresh-crash", Status: "exited", ExitCode: 1, State: "exited (1)", RestartPolicy: "no", FinishedAt: now.Add(-time.Hour)},
	}}
	result := checkContainers(facts, checkTestPolicy)
	// 돌아야 하는 container가 멈춘 것은 오래전이어도 fail이다. policy가 없는 것은 최근에 멈춘 것만 경고한다.
	if result.Status != StatusFail || !strings.Contains(result.Summary, "agent") || !strings.Contains(result.Summary, "fresh-crash") || strings.Contains(result.Summary, "old-test") {
		t.Fatalf("result = %+v", result)
	}
	facts.Containers = facts.Containers[1:2]
	if result := checkContainers(facts, checkTestPolicy); result.Status != StatusPass {
		t.Fatalf("an old stop without a restart policy = %+v", result)
	}
}

func TestCheckContainersFailAStopWithCodeZeroUnderAnAlwaysPolicy(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	facts := checkFacts{Now: now, Containers: []ctrListItem{
		{Name: "web", Status: "exited", ExitCode: 0, State: "exited (0)", RestartPolicy: "always", FinishedAt: now.AddDate(0, 0, -3)},
		{Name: "api", Status: "exited", ExitCode: 0, State: "exited (0)", RestartPolicy: "unless-stopped", FinishedAt: now.AddDate(0, 0, -3)},
		{Name: "migrate", Status: "exited", ExitCode: 0, State: "exited (0)", RestartPolicy: "on-failure", FinishedAt: now.Add(-time.Hour)},
	}}
	result := checkContainers(facts, checkTestPolicy)
	// on-failure는 코드 0이면 다시 띄우지 않으므로 끝난 작업이다.
	if result.Status != StatusFail || !strings.Contains(result.Summary, "web") || !strings.Contains(result.Summary, "api") || strings.Contains(result.Summary, "migrate") {
		t.Fatalf("result = %+v", result)
	}
	policy := checkTestPolicy
	policy.acceptContainers = []string{"web", "api"}
	if result := checkContainers(facts, policy); result.Status != StatusPass {
		t.Fatalf("accepted containers = %+v", result)
	}
}

// 재부팅 요약은 원인을 밝힌다. 새 커널이 설치됐는지, 커널 밖의 패키지가 재부팅을 요구하는지, 언제부터 기다렸는지다.
func TestCheckRebootNamesTheReason(t *testing.T) {
	since := time.Date(2026, 7, 21, 15, 45, 2, 0, time.Local)
	now := since.Add(115*24*time.Hour + time.Hour)
	boot := time.Date(2026, 2, 25, 17, 2, 23, 0, time.Local)
	kernels := []string{"6.17.0-14-generic", "6.17.0-41-generic"}
	kernelPackages := []string{"linux-base", "linux-image-6.17.0-19-generic", "linux-image-6.17.0-41-generic"}
	for name, test := range map[string]struct {
		facts checkFacts
		want  string
	}{
		"kernel": {checkFacts{Reboot: checkReboot{Flag: true, Since: since, Packages: kernelPackages, Running: kernels[0], Kernels: kernels, Boot: boot}},
			T("check.reboot.kernel", "6.17.0-14-generic", "6.17.0-41-generic")},
		"kernel and packages": {checkFacts{Reboot: checkReboot{Flag: true, Since: since, Packages: append(slices.Clone(kernelPackages), "libc6", "dbus"), Running: kernels[0], Kernels: kernels}},
			T("check.reboot.kernel_packages", "6.17.0-14-generic", "6.17.0-41-generic", 2)},
		"packages only": {checkFacts{Reboot: checkReboot{Flag: true, Since: since, Packages: []string{"libc6", "dbus", "systemd", "openssl"}, Running: kernels[1], Kernels: kernels}},
			T("check.reboot.packages", "libc6, dbus, systemd (+1)")},
		"new kernel without the flag": {checkFacts{Reboot: checkReboot{Running: kernels[0], Kernels: kernels}},
			T("check.reboot.kernel", "6.17.0-14-generic", "6.17.0-41-generic")},
	} {
		result := checkRebootResult(test.facts)
		if result.Status != StatusWarn || result.Summary != test.want {
			t.Errorf("%s: summary = %q, want %q", name, result.Summary, test.want)
		}
	}
	result := checkRebootResult(checkFacts{Now: now, Reboot: checkReboot{Flag: true, Since: since, Packages: kernelPackages, Running: kernels[0], Kernels: kernels, Boot: boot}})
	want := []Evidence{
		{Label: T("check.reboot.evidence_request"), Value: T("check.reboot.since", auditLoginTime(since), 115)},
		{Label: T("check.reboot.evidence_kernels"), Value: "6.17.0-41-generic\n6.17.0-14-generic  " + T("check.reboot.kernel_running_since", auditLoginTime(boot))},
		{Label: T("check.reboot.evidence_packages"), Value: strings.Join(kernelPackages, "\n")},
	}
	if !reflect.DeepEqual(result.Evidence, want) {
		t.Fatalf("evidence = %+v", result.Evidence)
	}
	if result := checkRebootResult(checkFacts{Reboot: checkReboot{Running: kernels[1], Kernels: kernels}}); result.Status != StatusPass {
		t.Fatalf("newest running = %+v", result)
	}
}

// 재부팅을 요청한 패키지가 많으면 -v 없이는 묶음마다 앞의 몇 줄만 보인다. -v와 JSON은 모두 담는다.
func TestCheckRebootShortensLongEvidenceWithoutVerbose(t *testing.T) {
	var packages []string
	for index := range checkRebootEvidenceLines + 4 {
		packages = append(packages, fmt.Sprintf("linux-image-6.17.0-%d-generic", index))
	}
	result := checkRebootResult(checkFacts{Reboot: checkReboot{Flag: true, Packages: packages}})
	if got := result.Evidence[len(result.Evidence)-1].Value; got != strings.Join(packages, "\n") {
		t.Fatalf("the result must keep every package: %q", got)
	}
	var short, full strings.Builder
	printResultDetail(&short, result, false, false)
	printResultDetail(&full, result, true, false)
	if !strings.Contains(short.String(), packages[checkRebootEvidenceLines-1]) || strings.Contains(short.String(), packages[checkRebootEvidenceLines]) ||
		!strings.Contains(short.String(), T("cli.evidence_more", 4)) {
		t.Fatalf("without -v:\n%s", short.String())
	}
	if !strings.Contains(full.String(), packages[len(packages)-1]) || strings.Contains(full.String(), T("cli.evidence_more", 4)) {
		t.Fatalf("with -v:\n%s", full.String())
	}
	// 줄 수 이하의 묶음은 그대로 보인다.
	result = checkRebootResult(checkFacts{Reboot: checkReboot{Flag: true, Packages: packages[:checkRebootEvidenceLines]}})
	short.Reset()
	printResultDetail(&short, result, false, false)
	if strings.Contains(short.String(), "…") || !strings.Contains(short.String(), packages[checkRebootEvidenceLines-1]) {
		t.Fatalf("a short list was cut:\n%s", short.String())
	}
}

// 결과 줄은 요약을 160 byte에서 자른다(firstLine). 클라우드 커널 이름은 길고 한국어·일본어는 글자당 3 byte라, 가장 긴 재부팅 요약도 그 안에 들어야 한다.
func TestCheckRebootSummaryFitsTheResultLine(t *testing.T) {
	loadCatalogs()
	for _, language := range supportedLanguages {
		format, ok := catalogs[language].text("check.reboot.kernel_packages")
		if !ok {
			t.Fatalf("%s: missing", language)
		}
		summary := fmt.Sprintf(format, "6.17.0-1011-oracle-fips", "7.0.0-1013-oracle-fips", 99)
		if len(summary) > 160 {
			t.Errorf("%s: %d bytes: %q", language, len(summary), summary)
		}
	}
}

// /boot에 없는 커널(WSL, 직접 넣은 커널)은 설치된 커널과 비교할 기준이 없다.
func TestCheckRebootSkipsAKernelOutsideBoot(t *testing.T) {
	if got := checkRebootResult(checkFacts{Reboot: checkReboot{Running: "6.6.87.2-microsoft-standard-WSL2", Kernels: []string{"6.8.0-48-generic"}}}); got.Status != StatusPass {
		t.Fatalf("/boot에 없는 커널 = %s %q", got.Status, got.Summary)
	}
}

func TestCheckUpdatesParsesTheAptCheckOutput(t *testing.T) {
	for name, test := range map[string]struct {
		stderr          string
		runErr          error
		total, security int
		status          Status
	}{
		"no security update":     {stderr: "11;0", total: 11, status: StatusPass},
		"security updates":       {stderr: "3;2\n", total: 3, security: 2, status: StatusWarn},
		"empty output":           {stderr: "", status: StatusSkip},
		"not a number":           {stderr: "eleven;none", status: StatusSkip},
		"three fields":           {stderr: "11;0;1", status: StatusSkip},
		"nonzero exit":           {stderr: "E: Error: BrokenCount > 0", runErr: errors.New("exit status 1"), status: StatusSkip},
		"timed out":              {runErr: context.DeadlineExceeded, status: StatusSkip},
		"timed out after output": {stderr: "11;0", runErr: fmt.Errorf("apt-check: %w", context.DeadlineExceeded), status: StatusSkip},
	} {
		total, security, err := parseAptCheck(test.stderr, test.runErr)
		if total != test.total || security != test.security {
			t.Errorf("%s: total %d, security %d", name, total, security)
		}
		result := checkUpdatesResult(checkFacts{Updates: checkUpdates{Total: total, Security: security, Err: err}})
		if result.Status != test.status {
			t.Errorf("%s: %s %q", name, result.Status, result.Summary)
		}
		if test.status == StatusSkip && result.Summary == "" {
			t.Errorf("%s: skip without a reason", name)
		}
	}
	if _, _, err := parseAptCheck("", context.DeadlineExceeded); !errors.Is(err, errCheckAptCheckTimeout) {
		t.Fatalf("timeout = %v", err)
	}
	if _, _, err := parseAptCheck("E: broken", errors.New("exit status 1")); err == nil || !strings.Contains(err.Error(), "E: broken") {
		t.Fatalf("exit error = %v", err)
	}
}

func TestCheckUpdatesSummaryNextAndEvidence(t *testing.T) {
	updated := time.Date(2026, 11, 20, 6, 30, 0, 0, time.Local)
	now := updated.Add(11*24*time.Hour + time.Hour)
	result := checkUpdatesResult(checkFacts{Now: now, Updates: checkUpdates{Total: 3, Security: 2, Updated: updated}})
	if result.Status != StatusWarn || result.Summary != T("check.updates.count", 2, 3) || result.Next != "apt list --upgradable" {
		t.Fatalf("warn = %+v", result)
	}
	want := []Evidence{{Label: T("check.updates.evidence_updated"), Value: T("check.updates.since", auditLoginTime(updated), 11)}}
	if !reflect.DeepEqual(result.Evidence, want) {
		t.Fatalf("evidence = %+v", result.Evidence)
	}
	// stamp 파일이 없으면 마지막 apt update 시각을 모른다. 근거를 지어내지 않는다.
	result = checkUpdatesResult(checkFacts{Now: now, Updates: checkUpdates{Total: 11}})
	if result.Status != StatusPass || result.Next != "" || len(result.Evidence) != 0 {
		t.Fatalf("pass without stamp = %+v", result)
	}
}

func TestCheckUpdatesSkipsWithoutAptCheckOrSource(t *testing.T) {
	result := checkUpdatesResult(checkFacts{Updates: checkUpdates{Err: errCheckNoAptCheck}})
	if result.Status != StatusSkip || result.Summary != T("check.updates.no_apt_check") {
		t.Fatalf("no apt-check = %+v", result)
	}
	if result := checkUpdatesResult(checkFacts{Updates: checkUpdates{Err: fs.ErrPermission}}); result.Status != StatusSkip {
		t.Fatalf("unreadable = %+v", result)
	}
	// macOS처럼 원천이 없는 OS에서는 reboot과 같이 skip 줄을 남긴다.
	sources := checkTestSources()
	sources.reboot, sources.updates = nil, nil
	found := 0
	for _, result := range evaluateCheck(collectCheckFacts(t.Context(), sources, nil), checkTestPolicy) {
		if result.Probe == "check.reboot" || result.Probe == "check.updates" {
			found++
			if result.Status != StatusSkip || result.Summary != T("check.skip.unsupported_os") {
				t.Errorf("%s = %+v", result.Probe, result)
			}
		}
	}
	if found != 2 {
		t.Fatalf("reboot and updates rows = %d", found)
	}
}

func TestCheckUpdatesFollowsRebootAndCanBeAccepted(t *testing.T) {
	index := slices.Index(checkIDs, "updates")
	if index < 1 || checkIDs[index-1] != "reboot" {
		t.Fatalf("checkIDs = %v", checkIDs)
	}
	if err := validateCheckRules("check", []string{"updates"}, nil, nil, nil, nil, checkLimitsConfig{}, nil); err != nil {
		t.Fatalf("accept updates: %v", err)
	}
	results := evaluateCheck(checkFacts{Updates: checkUpdates{Total: 3, Security: 2}}, newCheckPolicy(checkConfig{Accept: []string{"updates"}}, ""))
	var updates Result
	for _, result := range results {
		if result.Probe == "check.updates" {
			updates = result
		}
	}
	if updates.Status != StatusSkip || updates.Metrics["accepted_status"] != StatusWarn || exitCode([]Result{updates}) != 0 {
		t.Fatalf("accepted updates = %+v", updates)
	}
	// 여러 호스트 표는 reboot 다음에 updates 열을 둔다. updates를 모르는 edc의 호스트는 그 칸이 —다.
	row := checkHostFromCapture(remoteCapture{Stdout: checkTestRemoteReport})
	row.Host = "alpha"
	lines := strings.Split(strings.TrimSpace(formatCheckGroup([]checkHostRow{row}, 0)), "\n")
	header, cells := strings.Fields(lines[0]), strings.Fields(lines[1])
	column := slices.Index(header, "updates")
	if column < 1 || header[column-1] != "reboot" || len(header) != len(checkIDs)+2 || len(cells) != len(header) || cells[column] != "—" {
		t.Fatalf("table:\n%s", strings.Join(lines, "\n"))
	}
}

func TestCheckUpdatesPermissionErrorDoesNotAskForRoot(t *testing.T) {
	err := &fs.PathError{Op: "fork/exec", Path: aptCheckPath, Err: fs.ErrPermission}
	result := checkUpdatesResult(checkFacts{Updates: checkUpdates{Err: err}})
	if result.Status != StatusSkip || result.Summary == T("check.skip.needs_root", "apt-check") || !strings.Contains(result.Summary, "apt-check") {
		t.Fatalf("result = %+v", result)
	}
}

func TestCheckUpdatesStampLaterThanNow(t *testing.T) {
	now := time.Date(2026, 11, 20, 6, 30, 0, 0, time.Local)
	updated := now.Add(26 * time.Hour)
	result := checkUpdatesResult(checkFacts{Now: now, Updates: checkUpdates{Total: 3, Security: 0, Updated: updated}})
	want := []Evidence{{Label: T("check.updates.evidence_updated"), Value: T("check.updates.since_future", auditLoginTime(updated))}}
	if result.Status != StatusPass || !reflect.DeepEqual(result.Evidence, want) {
		t.Fatalf("result = %+v", result)
	}
}
