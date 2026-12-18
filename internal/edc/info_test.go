package edc

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestInfoResourcesRanksRSSWithoutChangingTheProcessList(t *testing.T) {
	processes := []topProcess{{PID: 1, CPU: 100, RSS: 1 << 20, Threads: 2, Command: "cpu-heavy"}, {PID: 2, RSS: 4 << 30, Threads: 3, Command: "/apps/memory-heavy"}, {PID: 3, RSS: 2 << 30, Command: "second"}, {PID: 4, RSS: 1 << 30, Command: "third"}}
	var output strings.Builder
	printInfoResources(&output, infoMemory{Total: 8 << 30, Available: 3 << 30, Basis: "test estimate", Details: []infoMemoryDetail{{"Cache", 1 << 30}}}, nil, infoSignals{}, processes, nil, []infoCapability{{"CPU wait / I/O latency", "permission required", "missing CAP_BPF\nCAP_PERFMON"}}, false, true)
	text := output.String()
	for _, want := range []string{"📊 Memory Status", "Available: 3.00 GB", "Basis: test estimate", "Cache: 1.00 GB", "Processes observed: 4", "Threads observed: 5 (counted for 2 of 4 processes)", "memory-heavy", "permission required", "missing CAP_BPF CAP_PERFMON"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q: %s", want, text)
		}
	}
	if strings.Contains(text, "\033") || processes[0].PID != 1 {
		t.Fatalf("output must have no color and keep the input order: %s", text)
	}
	var compact strings.Builder
	printInfoProcesses(&compact, processes, nil, nil, false, false)
	if strings.Contains(compact.String(), "cpu-heavy") || strings.Contains(compact.String(), "Top threads") {
		t.Fatalf("the short form shows only the three RSS leaders: %s", compact.String())
	}
	if strings.Index(text, "memory-heavy") > strings.Index(text, "second") || strings.Index(text, "second") > strings.Index(text, "third") {
		t.Fatalf("RSS order is incorrect: %s", text)
	}
}

func TestInfoResourcesDistinguishesErrorsAndUnsupportedFeatures(t *testing.T) {
	var output strings.Builder
	printInfoResources(&output, infoMemory{}, errors.New("Mach read failed"), infoSignals{}, nil, errors.New("process read failed"), []infoCapability{{"PSI", "unsupported", "Linux-only"}}, false, false)
	text := output.String()
	for _, want := range []string{"Unavailable: Mach read failed", "Unavailable: process read failed"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q: %s", want, text)
		}
	}
	if strings.Contains(text, "Used:") || strings.Contains(text, "Processes observed: 0") || strings.Contains(text, "NaN") {
		t.Fatalf("unreadable data must not look like zero usage: %s", text)
	}
}

func TestInfoSnapshotCollectorsReadLocalData(t *testing.T) {
	memory, err := collectInfoMemory()
	if err != nil || memory.Total == 0 || memory.Available > memory.Total || memory.Basis == "" {
		t.Fatalf("memory = %+v, %v", memory, err)
	}
	processes, err := collectInfoProcesses()
	if err != nil || len(processes) == 0 {
		t.Fatalf("processes = %d, %v", len(processes), err)
	}
	if capabilities := collectInfoCapabilities(); len(capabilities) != 3 {
		t.Fatalf("capabilities = %+v", capabilities)
	}
}

func TestInfoCompactMemoryKeepsValuesAndMovesExplanationToVerbose(t *testing.T) {
	memory := infoMemory{Total: 8 << 30, Available: 3 << 30, Basis: "availability estimate, not pressure", Details: []infoMemoryDetail{{"File-backed", 1 << 30}, {"Wired", 2 << 30}, {"Compressed physical", 0}, {"Compressed original", 0}}}
	var compact, verbose strings.Builder
	printInfoResources(&compact, memory, nil, infoSignals{}, nil, nil, nil, false, false)
	printInfoResources(&verbose, memory, nil, infoSignals{}, nil, nil, nil, false, true)
	section := strings.Split(strings.Split(compact.String(), "Memory Status\n")[1], "\n\n")[0]
	if len(strings.Split(section, "\n")) != 4 {
		t.Fatalf("compact memory must use four value rows: %q", section)
	}
	for _, want := range []string{"Used: 5.00 GB / 8.00 GB", "Available: 3.00 GB", "Swap: none", "File-backed: 1.00 GB", "Wired: 2.00 GB", "Compressed physical: 0.00 GB", "Compressed original: 0.00 GB"} {
		if !strings.Contains(section, want) {
			t.Fatalf("compact output lost %q: %q", want, section)
		}
	}
	if strings.Contains(compact.String(), "Basis:") || !strings.Contains(verbose.String(), "Basis: availability estimate, not pressure") || !strings.Contains(verbose.String(), "counters can overlap") {
		t.Fatal("verbose must retain the calculation and overlap notes")
	}
}

func TestInfoProcessSnapshotUsesRSSNotFootprint(t *testing.T) {
	base := []topProcess{{PID: 1, Command: "alpha", RSS: 2 << 20, Threads: 1}, {PID: 2, Command: "beta", RSS: 1 << 20, Threads: 2}}
	withFootprint := append([]topProcess(nil), base...)
	withFootprint[0].Memory, withFootprint[0].MemoryValid = 1<<20, true
	withFootprint[1].Memory, withFootprint[1].MemoryValid = 9<<30, true
	var plain, footprint strings.Builder
	printInfoResources(&plain, infoMemory{Total: 1, Available: 1}, nil, infoSignals{}, base, nil, nil, false, false)
	printInfoResources(&footprint, infoMemory{Total: 1, Available: 1}, nil, infoSignals{}, withFootprint, nil, nil, false, false)
	if plain.String() != footprint.String() {
		t.Fatalf("process output changed with footprint:\n%s\n%s", plain.String(), footprint.String())
	}
	alpha, beta := strings.Index(plain.String(), "PID 1       alpha"), strings.Index(plain.String(), "PID 2       beta")
	if alpha < 0 || beta < 0 || alpha > beta || !strings.Contains(plain.String(), "2.0 MB") || !strings.Contains(plain.String(), "1.0 MB") {
		t.Fatalf("processes are not in RSS order: %q", plain.String())
	}
}

func TestInfoCompactSystemKeepsHostIdentityAndVerboseKernel(t *testing.T) {
	details := hostDetails{Hostname: "host", System: "darwin", OS: "macOS", Version: "27", Machine: "arm64", Processor: "long kernel build string", Release: "27.0", Model: "M4", Cores: 16, MemoryTotal: 64 << 30}
	public := &publicNetworkInfo{IP: "192.0.2.1", City: "city", Region: "region", Country: "country", Timezone: "zone", Org: "provider"}
	var compact, verbose strings.Builder
	printInfo(&compact, "test", details, nil, nil, public, infoSignals{}, false, false)
	printInfo(&verbose, "test", details, nil, nil, public, infoSignals{}, false, true)
	for _, want := range []string{"host", "macOS 27", "arm64", "M4", "16 cores", "64.00 GB", "Files (edc soft/hard)", "192.0.2.1", "city", "region", "country", "zone", "provider"} {
		if !strings.Contains(compact.String(), want) {
			t.Fatalf("compact system lost %q", want)
		}
	}
	if strings.Contains(compact.String(), "Description :") || strings.Contains(compact.String(), details.Processor) || !strings.Contains(verbose.String(), details.Processor) || !strings.Contains(verbose.String(), details.Release) {
		t.Fatal("verbose must retain the full kernel data")
	}
}

func TestInfoListenShowsExposedPortsAndCountsLoopback(t *testing.T) {
	sockets := []listenSocket{{Proto: "tcp", Address: "127.0.0.1", Port: 80, Process: "local", PID: "1"}}
	for port := 1; port <= infoListenRows+2; port++ {
		sockets = append(sockets, listenSocket{Proto: "tcp", Address: "*", Port: 1000 + port, Process: "app", PID: "2"})
	}
	sockets = append(sockets, listenSocket{Proto: "udp", Address: "192.0.2.10", Port: 53})
	result := Result{Status: StatusPass, Metrics: map[string]interface{}{"sockets": sockets}}

	var compact strings.Builder
	printInfoListen(&compact, result, nil, true, false, false)
	text := compact.String()
	for _, want := range []string{"TCP 8 · UDP 1 · Non-loopback bindings 8 (all 7 · specific 1) · Loopback 1", "1001   tcp  *  all interfaces  app (2)", "… 3 more · edc listen", "└── Sockets of other accounts are hidden without root"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q가 없다:\n%s", want, text)
		}
	}
	if strings.Contains(text, "local (1)") {
		t.Fatalf("-v 없이 loopback 소켓을 나열했다:\n%s", text)
	}

	var verbose strings.Builder
	printInfoListen(&verbose, result, nil, false, false, true)
	text = verbose.String()
	// 프로세스를 모르는 소켓도 포트는 보여 준다. 이름 자리는 없음으로 적는다.
	for _, want := range []string{"local (1)", "80     tcp  127.0.0.1   loopback", "53     udp  192.0.2.10  specific address  -"} {
		if !strings.Contains(text, want) {
			t.Fatalf("-v에 %q가 없다:\n%s", want, text)
		}
	}
	if strings.Contains(text, "more") || strings.Contains(text, "without root") {
		t.Fatalf("-v가 목록을 자르거나 쓰지 않을 안내를 붙였다:\n%s", text)
	}
}

func TestInfoVerboseListenSummarizesConnectionsProcessesAndBacklog(t *testing.T) {
	sockets := []listenSocket{
		{Proto: "tcp", Address: "0.0.0.0", Port: 22, Process: "sshd", PID: "10", HasQueue: true, SendQ: 128},
		{Proto: "tcp", Address: "0.0.0.0", Port: 8080, Process: "java", PID: "20", HasQueue: true, RecvQ: 7, SendQ: 100},
		{Proto: "tcp", Address: "192.0.2.10", Port: 5900, Process: "qemu-kvm", PID: "30"},
		{Proto: "tcp", Address: "192.0.2.10", Port: 5901, Process: "qemu-kvm", PID: "31"},
		{Proto: "tcp", Address: "192.0.2.10", Port: 5902, Process: "qemu-kvm", PID: "31"},
	}
	result := Result{Status: StatusPass, Metrics: map[string]interface{}{"sockets": sockets}}
	connections := &infoTCPConnections{
		States:  map[string]int{"established": 9, "close-wait": 2},
		Inbound: map[int]int{22: 1, 8080: 6},
	}
	var verbose strings.Builder
	printInfoListen(&verbose, result, connections, false, false, true)
	text := verbose.String()
	for _, want := range []string{
		"├── TCP connections: 9 established · 2 close-wait",
		"├── Inbound connections by port (established)\n│   8080   java                 6\n│   22     sshd                 1\n",
		"├── Listening sockets by process\n│   qemu-kvm             3 sockets · 2 processes\n│   sshd                 1 socket\n",
		"├── Accept queue backlog (queued/limit)\n│   8080   java                 7/100\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q가 없다:\n%s", want, text)
		}
	}
	// 요약은 socket 목록 앞에 온다.
	if strings.Index(text, "Accept queue") > strings.Index(text, "22     tcp") {
		t.Fatalf("요약이 socket 목록 뒤에 있다:\n%s", text)
	}

	var compact strings.Builder
	printInfoListen(&compact, result, connections, false, false, false)
	for _, unwanted := range []string{"TCP connections", "Inbound connections", "by process", "Accept queue"} {
		if strings.Contains(compact.String(), unwanted) {
			t.Fatalf("기본 출력에 %q가 있다:\n%s", unwanted, compact.String())
		}
	}
}

func TestInfoInterfaceTagsNameWhatTheAddressDoesNotSay(t *testing.T) {
	cases := []struct {
		iface interfaceDetails
		want  string
	}{
		{interfaceDetails{Name: "en0", Address: "192.168.1.92", Mask: "255.255.255.0"}, ""},
		{interfaceDetails{Name: "en9", Address: "169.254.5.180", Mask: "255.255.0.0"}, "link-local"},
		{interfaceDetails{Name: "bridge101", Address: "192.168.156.0", Mask: "255.255.255.0"}, "network address"},
		{interfaceDetails{Name: "utun9", Address: "100.65.168.177", Mask: "255.255.255.255"}, "tunnel"},
		{interfaceDetails{Name: "wg0", Address: "10.8.0.0", Mask: "255.255.255.254"}, "tunnel"},
		{interfaceDetails{Name: "eth1", Address: "10.0.0.0", Mask: "255.255.255.255"}, ""},
	}
	for _, test := range cases {
		if got := strings.Join(infoInterfaceTags(test.iface), ", "); got != test.want {
			t.Errorf("%s %s/%s: tags = %q, want %q", test.iface.Name, test.iface.Address, test.iface.Mask, got, test.want)
		}
	}
}

// 기본 경로를 가진 인터페이스가 맨 위에 오고, 나머지는 이름 순서를 지킨다.
func TestInfoLocalIPListsTheDefaultRouteFirst(t *testing.T) {
	interfaces := []interfaceDetails{
		{Name: "bridge0", Address: "10.0.0.3", Mask: "255.255.255.0"},
		{Name: "en0", Address: "192.168.1.92", Mask: "255.255.255.0", Gateway: "192.168.1.1"},
		{Name: "en9", Address: "169.254.5.180", Mask: "255.255.0.0"},
	}
	var output strings.Builder
	printInfo(&output, "test", hostDetails{Hostname: "host"}, interfaces, nil, nil, infoSignals{}, false, false)
	text := output.String()
	en0, bridge, en9 := strings.Index(text, "en0 "), strings.Index(text, "bridge0 "), strings.Index(text, "en9 ")
	if en0 < 0 || en0 > bridge || bridge > en9 || !strings.Contains(text, "Gateway: 192.168.1.1") || !strings.Contains(text, "/16 · link-local") {
		t.Fatalf("local IP order or tags are wrong:\n%s", text)
	}
}

func TestInfoProcessSizeUsesTheUnitsOfTheOtherSections(t *testing.T) {
	for bytes, want := range map[uint64]string{5 << 30: "5.00 GB", 995 << 20: "995.0 MB", 30 << 20: "30.0 MB", 512 << 10: "512 KB"} {
		if got := infoProcessSize(bytes); got != want {
			t.Errorf("infoProcessSize(%d) = %q, want %q", bytes, got, want)
		}
	}
}

// 주소를 해석하지 못한 소켓은 노출된 쪽으로 세고 unknown으로 적는다. 노출된 소켓이 없으면 내역을 붙이지 않는다.
func TestInfoListenBreaksExposedDownByScope(t *testing.T) {
	render := func(sockets ...listenSocket) string {
		var output strings.Builder
		printInfoListen(&output, Result{Status: StatusPass, Metrics: map[string]interface{}{"sockets": sockets}}, nil, false, false, false)
		return output.String()
	}
	mixed := render(
		listenSocket{Proto: "tcp", Address: "*", Port: 80, Process: "a", PID: "1"},
		listenSocket{Proto: "tcp", Address: "::", Port: 81, Process: "b", PID: "2"},
		listenSocket{Proto: "tcp", Address: "192.0.2.10", Port: 82, Process: "c", PID: "3"},
		listenSocket{Proto: "tcp", Address: "not-an-address", Port: 83, Process: "d", PID: "4"},
	)
	if !strings.Contains(mixed, "Non-loopback bindings 4 (all 2 · specific 1 · unknown 1)") || !strings.Contains(mixed, "83     tcp  not-an-address  unknown") {
		t.Fatalf("output:\n%s", mixed)
	}
	local := render(listenSocket{Proto: "tcp", Address: "127.0.0.1", Port: 80, Process: "a", PID: "1"})
	if !strings.Contains(local, "Non-loopback bindings 0 · ") || strings.Contains(local, "Non-loopback bindings 0 (") {
		t.Fatalf("output:\n%s", local)
	}
}

// 메모리를 읽지 못해도 호스트 정보에서 읽은 swap은 보여 준다.
func TestInfoMemoryStatusKeepsSwapWhenMemoryCannotBeRead(t *testing.T) {
	var output strings.Builder
	printInfoResources(&output, infoMemory{SwapUsed: 1 << 30, SwapTotal: 4 << 30}, errors.New("Mach read failed"), infoSignals{}, nil, nil, nil, false, false)
	if !strings.Contains(output.String(), "Unavailable: Mach read failed") || !strings.Contains(output.String(), "Swap: 1.00 GB / 4.00 GB (25.00%)") {
		t.Fatalf("swap must stay when memory is unavailable:\n%s", output.String())
	}
}

func TestInfoMemoryStatusShowsSwapAndSystemSectionDoesNot(t *testing.T) {
	var memory, system strings.Builder
	printInfoResources(&memory, infoMemory{Total: 8 << 30, Available: 3 << 30, SwapUsed: 1 << 30, SwapTotal: 4 << 30}, nil, infoSignals{}, nil, nil, nil, false, false)
	printInfo(&system, "test", hostDetails{Hostname: "host", SwapUsed: 1 << 30, SwapTotal: 4 << 30}, nil, nil, nil, infoSignals{}, false, false)
	if !strings.Contains(memory.String(), "Swap: 1.00 GB / 4.00 GB (25.00%)") || strings.Contains(system.String(), "Swap") {
		t.Fatalf("swap must be in Memory Status only:\n%s\n%s", memory.String(), system.String())
	}
}

// 용량과 사용량이 바이트까지 같은 마운트는 같은 디스크이므로 경로가 가장 짧은 마운트 한 줄로 접는다. -v는 접지 않는다.
func TestInfoDiskCollapsesMountsThatShareAVolume(t *testing.T) {
	parent := t.TempDir()
	short, long, other := parent+"/a", parent+"/recovery-volume", parent+"/other"
	for _, dir := range []string{short, long, other} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	disks := []diskDetails{
		{Mount: long, Device: "/dev/disk3s3", FSType: "apfs", Used: 90, Total: 100, Percent: 90},
		{Mount: short, Device: "/dev/disk3s1", FSType: "apfs", Used: 90, Total: 100, Percent: 90},
		{Mount: other, Device: "/dev/disk4", Used: 10, Total: 200, Percent: 5},
	}
	var compact, verbose strings.Builder
	printDiskUsage(&compact, disks, nil, false, false)
	printDiskUsage(&verbose, disks, nil, false, true)
	if !strings.Contains(compact.String(), "/dev/disk3s1") || strings.Contains(compact.String(), "/dev/disk3s3") || !strings.Contains(compact.String(), "/dev/disk4") || !strings.Contains(compact.String(), " · 2 mounts") {
		t.Fatalf("shared mounts must collapse into the shortest one:\n%s", compact.String())
	}
	if strings.Count(verbose.String(), "/dev/disk") != 3 || strings.Contains(verbose.String(), "mounts") {
		t.Fatalf("-v must list every mount:\n%s", verbose.String())
	}
}

// 같은 장치를 여러 경로에 붙인 경우와 같은 APFS 컨테이너의 볼륨은 접고, 그 밖에는 용량과 사용량이 바이트까지 같아도 접지 않는다.
// 이름이 diskNsM이어도 APFS로 확인되지 않으면 같은 디스크의 다른 파티션일 수 있으므로 접지 않는다.
func TestInfoDiskFoldsOnlyWhatShareACapacity(t *testing.T) {
	cases := []struct {
		name    string
		disks   []diskDetails
		visible int
	}{
		{"different devices", []diskDetails{{Device: "/dev/sda1"}, {Device: "/dev/sdb1"}}, 2},
		{"one device on two paths", []diskDetails{{Device: "/dev/sdb1"}, {Device: "/dev/sdb1"}}, 1},
		{"volumes of one APFS container", []diskDetails{{Device: "/dev/disk3s1s1", FSType: "apfs"}, {Device: "/dev/disk3s3", FSType: "apfs"}}, 1},
		{"APFS volumes of two containers", []diskDetails{{Device: "/dev/disk3s1", FSType: "apfs"}, {Device: "/dev/disk4s1", FSType: "apfs"}}, 2},
		{"partitions of one disk that are not APFS", []diskDetails{{Device: "/dev/disk5s1", FSType: "exfat"}, {Device: "/dev/disk5s2", FSType: "exfat"}}, 2},
		{"partitions of one disk of an unknown type", []diskDetails{{Device: "/dev/disk6s1"}, {Device: "/dev/disk6s2"}}, 2},
		{"an APFS volume and a partition of the same disk", []diskDetails{{Device: "/dev/disk7s1", FSType: "apfs"}, {Device: "/dev/disk7s2", FSType: "hfs"}}, 2},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			disks := make([]diskDetails, len(test.disks))
			for index, disk := range test.disks {
				disk.Mount = fmt.Sprintf("%s/m%d", parent, index)
				if err := os.Mkdir(disk.Mount, 0o755); err != nil {
					t.Fatal(err)
				}
				disk.Used, disk.Total, disk.Percent = 50, 100, 50
				disks[index] = disk
			}
			shown, shared := collapseSharedDisks(disks)
			if len(shown) != test.visible || (test.visible < len(disks)) != (len(shared) == 1) {
				t.Fatalf("shown = %+v, shared = %+v", shown, shared)
			}
		})
	}
}

func TestInfoDiskFamilyGroupsOnlyTheVolumesOfOneAPFSContainer(t *testing.T) {
	for _, test := range []struct{ device, fsType, want string }{
		{"/dev/disk3s1s1", "apfs", "disk3"}, {"/dev/disk3s3", "apfs", "disk3"}, {"/dev/disk10s2", "apfs", "disk10"},
		{"/dev/disk3", "apfs", "/dev/disk3"}, {"/dev/disk5s1", "exfat", "/dev/disk5s1"}, {"/dev/disk5s1", "", "/dev/disk5s1"},
		{"/dev/sda1", "apfs", "/dev/sda1"}, {"OrbStack:/OrbStack", "", "OrbStack:/OrbStack"},
	} {
		if got := diskFamily(test.device, test.fsType); got != test.want {
			t.Errorf("diskFamily(%q, %q) = %q, want %q", test.device, test.fsType, got, test.want)
		}
	}
}

// 모든 프로세스의 스레드 수를 읽었으면 일부만 읽었다는 설명을 붙이지 않는다.
func TestInfoProcessSnapshotOmitsTheCoverageNoteWhenEveryThreadCountIsKnown(t *testing.T) {
	processes := []topProcess{{PID: 1, RSS: 1 << 20, Threads: 2, Command: "a"}, {PID: 2, RSS: 2 << 20, Threads: 3, Command: "b"}}
	var output strings.Builder
	printInfoResources(&output, infoMemory{Total: 1, Available: 1}, nil, infoSignals{}, processes, nil, nil, false, false)
	if !strings.Contains(output.String(), "Threads observed: 5") || strings.Contains(output.String(), "counted for") {
		t.Fatalf("output:\n%s", output.String())
	}
}

// 메모리를 읽지 못해도 swap이 없는 호스트는 none으로 적는다.
func TestInfoMemoryStatusShowsNoSwapWhenMemoryCannotBeRead(t *testing.T) {
	var output strings.Builder
	printInfoResources(&output, infoMemory{}, errors.New("Mach read failed"), infoSignals{}, nil, nil, nil, false, false)
	if !strings.Contains(output.String(), "Swap: none") {
		t.Fatalf("output:\n%s", output.String())
	}
}

func TestInfoListenReportsUnavailableProbe(t *testing.T) {
	var output strings.Builder
	printInfoListen(&output, Result{Status: StatusSkip, Summary: "ss not found\nin PATH"}, nil, false, false, false)
	if output.String() != "\nListening Ports\n└── Unavailable: ss not found in PATH\n" {
		t.Fatalf("output = %q", output.String())
	}
}

// 기본 실행은 DNS로 IP만 받는다. 기관과 지역이 없으면 빈 칸을 늘어놓지 않고 그 줄을 뺀다.
func TestInfoPublicIPWithoutIPinfoOmitsRegion(t *testing.T) {
	var output strings.Builder
	printInfo(&output, "test", hostDetails{}, nil, nil, &publicNetworkInfo{IP: "192.0.2.1"}, infoSignals{}, false, false)
	if !strings.Contains(output.String(), "├── Public IP: 192.0.2.1\n") {
		t.Fatalf("IP 줄이 없다:\n%s", output.String())
	}
	if strings.Contains(output.String(), "Region:") || strings.Contains(output.String(), "192.0.2.1 ·") {
		t.Fatalf("없는 기관과 지역을 출력했다:\n%s", output.String())
	}
}

// python 확인은 shim에 따라 수백 ms가 걸려 -v에서만 한다. 확인하지 않았으면 없는 값을 적지 않는다.
func TestInfoRuntimeShowsPythonOnlyWhenChecked(t *testing.T) {
	var compact, verbose strings.Builder
	printInfo(&compact, "test", hostDetails{}, nil, nil, nil, infoSignals{}, false, false)
	printInfo(&verbose, "test", hostDetails{PythonVersion: "3.13.1"}, nil, nil, nil, infoSignals{}, false, true)
	if !strings.Contains(compact.String(), "├── Runtime: Go ") || strings.Contains(compact.String(), "Python") {
		t.Fatalf("기본 출력의 Runtime 줄이 틀렸다:\n%s", compact.String())
	}
	if !strings.Contains(verbose.String(), "├── Runtime: Python 3.13.1 · Go ") {
		t.Fatalf("-v에 python 버전이 없다:\n%s", verbose.String())
	}
}

func TestInfoDiskLongPathsDoNotMoveCapacityColumns(t *testing.T) {
	long := t.TempDir()
	device := "/Applications/" + strings.Repeat("long-device-", 12)
	root := diskDetails{Mount: "/", Device: "/dev/disk3s1s1", Used: 813 << 30, Total: 1024 << 30, Percent: 79.4}
	for _, verbose := range []bool{false, true} {
		var baseline, output strings.Builder
		printDiskUsageStyled(&baseline, []diskDetails{root}, nil, infoStyle{textStyle{width: 140}}, verbose)
		printDiskUsageStyled(&output, []diskDetails{root, {Mount: long, Device: device, Used: 808 << 30, Total: 1024 << 30, Percent: 78.9}}, nil, infoStyle{textStyle{width: 140}}, verbose)
		rootRow := strings.Split(output.String(), "\n")[2]
		baselineRow := strings.Split(baseline.String(), "\n")[2]
		if strings.TrimPrefix(rootRow, "├──") != strings.TrimPrefix(baselineRow, "└──") {
			t.Fatalf("long path moved root capacity: %q vs %q", rootRow, baselineRow)
		}
		for _, row := range strings.Split(output.String(), "\n") {
			if liveWidth(row) > 140 {
				t.Fatalf("row exceeds terminal width: %q", row)
			}
		}
		for _, want := range []string{"808.00 GB", "1.00 TB", "Free: 216.00 GB", "Device:"} {
			if !strings.Contains(output.String(), want) {
				t.Fatalf("missing %q: %s", want, output.String())
			}
		}
	}
}

func TestParseInfoSections(t *testing.T) {
	if sections, err := parseInfoSections(nil); sections != nil || err != nil {
		t.Fatalf("no args = %v, %v", sections, err)
	}
	sections, err := parseInfoSections([]string{"network", "disk", "network"})
	if err != nil || len(sections) != 2 || !sections["network"] || !sections["disk"] {
		t.Fatalf("network disk = %v, %v", sections, err)
	}
	if _, err := parseInfoSections([]string{"net"}); err == nil || !strings.Contains(err.Error(), "system, network, disk, memory, process, listen, limits") {
		t.Fatalf("unknown section error = %v", err)
	}
}

func TestInfoSectionVerbose(t *testing.T) {
	network := map[string]bool{"network": true}
	for _, test := range []struct {
		name              string
		sections          map[string]bool
		verbose, explicit bool
		want              bool
	}{
		{"full output stays compact", nil, false, false, false},
		{"full output with -v", nil, true, true, true},
		{"section defaults to detail", network, false, false, true},
		{"section with -v=false", network, false, true, false},
		{"section with -v", network, true, true, true},
	} {
		if got := infoSectionVerbose(test.sections, test.verbose, test.explicit); got != test.want {
			t.Errorf("%s = %v, want %v", test.name, got, test.want)
		}
	}
}

func TestInfoVerboseProcessesShowStatesStuckProcessesAndCPUTime(t *testing.T) {
	processes := []topProcess{
		{PID: 1, Command: "systemd", State: "S", RSS: 10 << 20, Threads: 1, CPUTime: 90 * time.Minute},
		{PID: 2, Command: "kthreadd", State: "S"},
		{PID: 30, Command: "rcu_gp", State: "I"},
		{PID: 400, Command: "qemu-kvm", State: "R", RSS: 32 << 30, Threads: 40, CPUTime: 50 * time.Hour},
		{PID: 501, Command: "nfsd", State: "D", PPID: 2},
		{PID: 777, Command: "defunct-child", State: "Z", PPID: 400},
		{PID: 800, Command: "odd", State: "X"},
	}
	var output strings.Builder
	threads := &infoThreadStates{Counts: map[string]int{"R": 1, "S": 2, "I": 1, "D": 7, "Z": 1, "X": 1},
		Stuck: []infoStuckThread{{PID: 400, TID: 412, Command: "IO iothread1"}, {PID: 501, TID: 501, Command: "nfsd"}}}
	printInfoProcesses(&output, processes, nil, threads, false, true)
	text := output.String()
	for _, want := range []string{
		"├── Thread states: 1 running · 2 sleeping · 1 idle kernel · 7 uninterruptible (D) · 1 zombie · 1 other\n",
		"├── Uninterruptible (D) threads · 5 more\n│   PID 400     TID 412     IO iothread1\n│   PID 501     TID 501     nfsd\n",
		"├── Zombie\n│   PID 777     defunct-child                        parent 400\n",
		"├── Top CPU time\n│   user + system time since the process started\n│   PID 400     qemu-kvm                                 2d 2h\n│   PID 1       systemd                                 1h 30m\n",
		"└── Top threads\n    PID 400     qemu-kvm                                    40\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	var unknown strings.Builder
	printInfoProcesses(&unknown, []topProcess{{PID: 1, Command: "launchd", RSS: 1 << 20}}, nil, nil, false, true)
	for _, absent := range []string{"Thread states", "Uninterruptible", "Zombie", "Top CPU time", "Top threads"} {
		if strings.Contains(unknown.String(), absent) {
			t.Fatalf("%q shown without data:\n%s", absent, unknown.String())
		}
	}
}

func TestInfoVerboseSystemShowsTopologyFirmwareSecurityAndTaint(t *testing.T) {
	taint := uint64(1<<9 | 1<<12 | 1<<29)
	signals := infoSignals{System: &infoSystemDetails{Sockets: 2, Cores: 32, Threads: 64, NUMANodes: 2, Virtualization: "VT-x",
		Governor: "performance", FreqDriver: "intel_pstate", Firmware: "Dell Inc. 2.22.2 (09/12/2024)", Security: "SELinux enforcing", Taint: &taint}}
	details := hostDetails{Hostname: "host", Uptime: time.Hour}
	var verbose, compact strings.Builder
	printInfoSystem(&verbose, details, signals, false, true)
	printInfoSystem(&compact, details, signals, false, false)
	for _, want := range []string{
		"├── CPU topology: 2 sockets · 32 cores · 64 threads · 2 NUMA nodes · VT-x\n",
		"├── CPU frequency: governor=performance · driver=intel_pstate\n",
		"├── Firmware: Dell Inc. 2.22.2 (09/12/2024)\n",
		"├── Security module: SELinux enforcing\n",
		"├── Kernel taint: W kernel warning · O out-of-tree module · bit 29\n",
		"├── Booted: ",
	} {
		if !strings.Contains(verbose.String(), want) {
			t.Fatalf("%q가 없다:\n%s", want, verbose.String())
		}
	}
	if strings.Contains(compact.String(), "CPU topology") || strings.Contains(compact.String(), "Booted") {
		t.Fatalf("기본 출력에 상세 줄이 있다:\n%s", compact.String())
	}
	// 읽지 못한 값은 줄을 빼고, 보안 모듈이 없다고 확인했으면 none이다. taint가 0이면 none이다.
	zero := uint64(0)
	lines := strings.Join(infoSystemDetailLines(textStyle{}, &infoSystemDetails{Taint: &zero}), "\n")
	if lines != "Kernel taint: none" {
		t.Fatalf("lines = %q", lines)
	}
	lines = strings.Join(infoSystemDetailLines(textStyle{}, &infoSystemDetails{Security: "none"}), "\n")
	if lines != "Security module: none" {
		t.Fatalf("lines = %q", lines)
	}
	lines = strings.Join(infoSystemDetailLines(textStyle{}, &infoSystemDetails{Sockets: 1, Cores: 4, Threads: 8, NUMANodes: 1}), "\n")
	if lines != "CPU topology: 1 socket · 4 cores · 8 threads · 1 NUMA node" {
		t.Fatalf("lines = %q", lines)
	}
}
