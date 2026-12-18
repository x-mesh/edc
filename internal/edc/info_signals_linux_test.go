//go:build linux

package edc

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unsafe"
)

func TestLinuxPlatformJoinsDMIAndHypervisor(t *testing.T) {
	tests := []struct {
		name, vendor, product, assetTag, flags string
		platform, virtual                      string
	}{
		{"cloud", "Amazon EC2", "m5.large", "", "fpu vme hypervisor lahf_lm", "Amazon EC2 m5.large", "virtual machine"},
		{"product repeats vendor", "Google", "Google Compute Engine", "", "fpu hypervisor", "Google Compute Engine", "virtual machine"},
		{"bare metal", "Dell Inc.", "PowerEdge R640", "", "fpu vme", "Dell Inc. PowerEdge R640", ""},
		// okrd-rca-central(OCI Ampere)의 실제 값이다. ARM cpuinfo에는 hypervisor flag가 없다.
		{"oci arm", "QEMU", "KVM Virtual Machine", "OracleCloud.com", "fp asimd evtstrm aes", "Oracle Cloud · QEMU KVM Virtual Machine", ""},
		{"qemu without name", "QEMU", "Standard PC (Q35 + ICH9, 2009)", "", "fpu", "QEMU Standard PC (Q35 + ICH9, 2009)", "virtual machine"},
		{"no dmi", "", "", "", "fpu", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if tt.vendor != "" {
				writeInfoFixture(t, root, "sys/class/dmi/id/sys_vendor", tt.vendor+"\n")
				writeInfoFixture(t, root, "sys/class/dmi/id/product_name", tt.product+"\n")
				writeInfoFixture(t, root, "sys/class/dmi/id/chassis_asset_tag", tt.assetTag+"\n")
			}
			writeInfoFixture(t, root, "proc/cpuinfo", "processor\t: 0\nflags\t\t: "+tt.flags+"\n")
			platform, virtual := linuxPlatform(root)
			if platform != tt.platform || virtual != tt.virtual {
				t.Fatalf("got (%q, %q), want (%q, %q)", platform, virtual, tt.platform, tt.virtual)
			}
		})
	}
}

func TestLinuxContainerMarkers(t *testing.T) {
	root := t.TempDir()
	if got := linuxContainer(root, false); got != "" {
		t.Fatalf("표식이 없는데 container = %q", got)
	}
	writeInfoFixture(t, root, "run/.containerenv", "")
	if got := linuxContainer(root, false); got != "podman" {
		t.Fatalf("container = %q", got)
	}
	writeInfoFixture(t, root, ".dockerenv", "")
	if got := linuxContainer(root, false); got != "docker" {
		t.Fatalf("container = %q", got)
	}
	if got := linuxContainer(root, true); got != "kubernetes" {
		t.Fatalf("container = %q", got)
	}
}

func TestParseLinuxVMStatValue(t *testing.T) {
	input := "pgfault 10\noom_kill 4\npswpout 7\n"
	if value, ok := parseLinuxVMStatValue(input, "oom_kill"); !ok || value != 4 {
		t.Fatalf("oom_kill = %d, %v", value, ok)
	}
	if _, ok := parseLinuxVMStatValue(input, "missing"); ok {
		t.Fatal("없는 counter를 읽었다")
	}
}

// adjtimex는 읽기만 하므로 권한 없이 실제 kernel에서 동작해야 한다.
func TestLinuxClockReadsKernelState(t *testing.T) {
	if linuxClock() == nil {
		t.Fatal("adjtimex를 읽지 못했다")
	}
}

func TestParseLinuxIPv6Default(t *testing.T) {
	zero := "00000000000000000000000000000000"
	input := zero + " 00 " + zero + " 00 fe800000000000000000000000000002 00000400 00000001 00000000 00000003 eno2\n" +
		zero + " 00 " + zero + " 00 fe800000000000000000000000000001 00000100 00000001 00000000 00000003 eno1\n" +
		// 기본 경로가 없으면 kernel은 lo에 reject 경로를 둔다.
		zero + " 00 " + zero + " 00 " + zero + " ffffffff 00000001 00000000 00200200 lo\n" +
		"20010db8000000000000000000000000 40 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 eno1\n"
	if got := parseLinuxIPv6Default(input); got != "fe80::1 dev eno1" {
		t.Fatalf("default = %q", got)
	}
	if got := parseLinuxIPv6Default(zero + " 00 " + zero + " 00 " + zero + " ffffffff 00000001 00000000 00200200 lo\n"); got != "" {
		t.Fatalf("기본 경로가 없는데 %q", got)
	}
}

func TestParseLinuxFileNrAndMountOptions(t *testing.T) {
	if got := parseLinuxFileNr("10240\t0\t9223372036854775807\n"); got == nil || got.Used != 10240 || got.Max != 9223372036854775807 {
		t.Fatalf("file-nr = %+v", got)
	}
	if parseLinuxFileNr("broken") != nil {
		t.Fatal("깨진 file-nr를 읽었다")
	}
	options := parseLinuxMountOptions("/dev/sda3 / ext4 rw,relatime 0 0\n/dev/sdb1 /mnt/my\\040disk xfs ro,noexec 0 0\n/dev/sdc1 / ext4 ro 0 0\n")
	if options["/mnt/my disk"] != "ro,noexec" || options["/"] != "ro" {
		t.Fatalf("options = %v", options)
	}
}

func TestReadLinuxLinkFollowsBridgeVLANAndBond(t *testing.T) {
	root := t.TempDir()
	write := func(name, file, value string) {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, file), []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lower := func(upper, name string) {
		if err := os.Symlink(filepath.Join("..", name), filepath.Join(root, upper, "lower_"+name)); err != nil {
			t.Fatal(err)
		}
	}
	physical := func(name, speed, duplex string) {
		write(name, "device", "")
		write(name, "uevent", "INTERFACE="+name)
		write(name, "speed", speed)
		write(name, "duplex", duplex)
	}
	// 20.20.0.10과 같은 구성: bridge ← VLAN ← bond(1G 두 개) ← NIC, 그리고 VM 탭.
	physical("em1", "1000", "full")
	physical("em2", "1000", "full")
	write("bond0", "uevent", "DEVTYPE=bond\nINTERFACE=bond0")
	write("bond0", "speed", "2000")
	write("bond0", "duplex", "full")
	lower("bond0", "em1")
	lower("bond0", "em2")
	write("bond0.821", "uevent", "DEVTYPE=vlan\nINTERFACE=bond0.821")
	write("bond0.821", "speed", "2000")
	lower("bond0.821", "bond0")
	write("vnet0", "speed", "10")
	write("ovirtmgmt", "uevent", "DEVTYPE=bridge\nINTERFACE=ovirtmgmt")
	lower("ovirtmgmt", "bond0.821")
	lower("ovirtmgmt", "vnet0")
	// jwserver68과 같은 구성: bridge가 10000을 알려 주지만 실제 uplink는 1G NIC다.
	physical("eno1", "1000", "full")
	write("br0", "uevent", "DEVTYPE=bridge\nINTERFACE=br0")
	write("br0", "speed", "10000")
	lower("br0", "eno1")
	// docker bridge는 veth만 물고 있다. vxlan은 물리 NIC 위에 있지만 따라가지 않는다.
	write("veth1", "speed", "10000")
	write("docker0", "uevent", "DEVTYPE=bridge\nINTERFACE=docker0")
	write("docker0", "speed", "10000")
	lower("docker0", "veth1")
	write("vxlan.calico", "uevent", "DEVTYPE=vxlan\nINTERFACE=vxlan.calico")
	write("vxlan.calico", "speed", "1000")
	lower("vxlan.calico", "eno1")
	// 두 uplink를 가진 bridge, 그리고 링크가 내려간 NIC.
	physical("eno2", "10000", "full")
	physical("eno3", "-1", "unknown")
	write("br1", "uevent", "DEVTYPE=bridge\nINTERFACE=br1")
	lower("br1", "eno1")
	lower("br1", "eno2")
	lower("br1", "eno3")
	// 물리 NIC가 아닌 장치에 speed만 있는 경우.
	write("br9", "speed", "10000")

	if err := os.Symlink(filepath.Join("..", "bond0"), filepath.Join(root, "em1", "master")); err != nil {
		t.Fatal(err)
	}
	// IP 없이 꽂혀 있는 10G 포트는 -v에 나오고, bond slave, VLAN을 얹은 NIC, 내려간 포트, bridge는 나오지 않는다.
	// 20.20.0.12는 bridge ← em1.821(VLAN) ← em1이라 em1에 master가 없고 upper_em1.821만 있다.
	physical("p2p2", "10000", "full")
	physical("em5", "10000", "full")
	write("em5.821", "uevent", "DEVTYPE=vlan\nINTERFACE=em5.821")
	if err := os.Symlink(filepath.Join("..", "em5.821"), filepath.Join(root, "em5", "upper_em5.821")); err != nil {
		t.Fatal(err)
	}
	// macvlan처럼 linuxUplinks가 따라 내려오지 않는 상위 장치만 있으면 NIC의 속도가 다른 곳에 나오지 않으므로 남긴다.
	physical("em6", "1000", "full")
	write("macvlan0", "uevent", "INTERFACE=macvlan0")
	if err := os.Symlink(filepath.Join("..", "macvlan0"), filepath.Join(root, "em6", "upper_macvlan0")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"p2p2": true, "em5": false, "em6": true, "em1": false, "eno3": false, "bond0": false, "br0": false, "vnet0": false} {
		if got := linuxStandaloneNIC(root, name); got != want {
			t.Fatalf("linuxStandaloneNIC(%s) = %v, want %v", name, got, want)
		}
	}

	for name, want := range map[string][2]string{
		"em1":          {"1 Gb/s", "1 Gb/s full"},
		"bond0":        {"2 Gb/s", "2 Gb/s full"},
		"bond0.821":    {"2 Gb/s via bond0", "2 Gb/s full via bond0"},
		"ovirtmgmt":    {"2 Gb/s via bond0", "2 Gb/s full via bond0"},
		"br0":          {"1 Gb/s via eno1", "1 Gb/s full via eno1"},
		"br1":          {"1 Gb/s via eno1, 10 Gb/s via eno2", "1 Gb/s full via eno1, 10 Gb/s full via eno2"},
		"docker0":      {"", ""},
		"vxlan.calico": {"", ""},
		"eno3":         {"", ""},
		"vnet0":        {"", ""},
		"br9":          {"", ""},
		"missing":      {"", ""},
	} {
		brief, detail := readLinuxLink(root, name)
		if brief != want[0] || detail != want[1] {
			t.Fatalf("%s = %q / %q, want %q / %q", name, brief, detail, want[0], want[1])
		}
	}
}

// 20.20.0.10의 구성이다. /는 sda3 위의 LVM thin pool에, /datastore는 nvme0n1 위의 multipath에, /boot는 sda2에 있다.
// sdb는 크기가 0인 가상 floppy이고, sr0은 광학 드라이브이며, dm 장치는 device 링크가 없어 물리 디스크가 아니다.
func TestLinuxPhysicalDisksFollowPartitionsLVMAndMultipath(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	disk := func(name, sectors, rotational, vendor, model string) {
		write(name+"/size", sectors)
		write(name+"/queue/rotational", rotational)
		write(name+"/device/model", model)
		if vendor != "" {
			write(name+"/device/vendor", vendor)
		}
	}
	slaves := func(name string, names ...string) {
		write(name+"/size", "100")
		for _, slave := range names {
			write(name+"/slaves/"+slave+"/.keep", "")
		}
	}
	disk("sda", "584843264", "1", "DELL", "PERC H730P Mini")
	write("sda/sda2/partition", "2")
	write("sda/sda3/partition", "3")
	disk("nvme0n1", "7814037168", "0", "", "INTEL SSDPEDKE040T7")
	disk("sdb", "0", "1", "Linux", "Virtual Floppy")
	disk("sdc", "1000", "0", "ATA", "Samsung SSD 870")
	disk("sr0", "2097151", "1", "HL-DT-ST", "DVD+-RW GU90N")
	write("sr0/device/type", "5")
	write("sda/device/type", "0")
	slaves("dm-0", "sda3")
	slaves("dm-1", "sda3")
	slaves("dm-2", "dm-0", "dm-1")
	slaves("dm-3", "dm-2")
	slaves("dm-5", "nvme0n1")
	slaves("dm-6", "dm-5")
	// 깊이 제한 없이 끝까지 따라간다: sdc 위에 dm 장치 12단.
	slaves("dm-100", "sdc")
	for level := 101; level < 112; level++ {
		slaves(fmt.Sprintf("dm-%d", level), fmt.Sprintf("dm-%d", level-1))
	}

	disks := []diskDetails{
		{Mount: "/", Device: "/dev/mapper/onn-root"},
		{Mount: "/boot", Device: "/dev/sda2"},
		{Mount: "/datastore", Device: "/dev/mapper/eui.0100p1"},
		{Mount: "/mnt/nfs", Device: "10.50.249.10:/nfs_vol"},
		{Mount: "/deep", Device: "/dev/mapper/deep"},
	}
	names := map[string]string{"/dev/mapper/onn-root": "dm-3", "/dev/sda2": "sda2", "/dev/mapper/eui.0100p1": "dm-6", "/dev/mapper/deep": "dm-111"}
	got := linuxPhysicalDisks(root, disks, func(device string) string { return names[device] })
	want := []infoPhysicalDisk{
		{Name: "nvme0n1", Kind: "SSD", Model: "INTEL SSDPEDKE040T7", Size: 7814037168 * 512, Mounts: []string{"/datastore"}},
		{Name: "sda", Kind: "HDD", Model: "DELL PERC H730P Mini", Size: 584843264 * 512, Mounts: []string{"/", "/boot"}},
		{Name: "sdc", Kind: "SSD", Model: "Samsung SSD 870", Size: 1000 * 512, Mounts: []string{"/deep"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("physical disks =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseLinuxMountTypes(t *testing.T) {
	types := parseLinuxMountTypes("/dev/sda3 / ext4 rw 0 0\nnas:/vol /mnt/my\\040nfs nfs4 rw 0 0\n")
	if types["/"] != "ext4" || types["/mnt/my nfs"] != "nfs4" {
		t.Fatalf("types = %v", types)
	}
}

func TestReadLinuxThreadStatesCountsEveryThread(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// qemu의 main thread는 S이고 vCPU thread는 R, I/O thread 하나는 D다. comm에 공백과 괄호가 있어도 마지막 ')' 뒤를 읽는다.
	write("400/task/400/stat", "400 (qemu-kvm) S 1 400 400 0")
	write("400/task/410/stat", "410 (CPU 0/KVM) R 1 400 400 0")
	write("400/task/412/stat", "412 (IO (iothread1)) D 1 400 400 0")
	write("501/task/501/stat", "501 (nfsd) D 2 0 0 0")
	write("777/task/777/stat", "777 (defunct) Z 400 0 0 0")
	write("self/task/1/stat", "1 (ignored) R 0 0 0 0")
	got := readLinuxThreadStates(root)
	want := &infoThreadStates{Counts: map[string]int{"S": 1, "R": 1, "D": 2, "Z": 1},
		Stuck: []infoStuckThread{{PID: 400, TID: 412, Command: "IO (iothread1)"}, {PID: 501, TID: 501, Command: "nfsd"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("thread states = %+v, want %+v", got, want)
	}
	if readLinuxThreadStates(t.TempDir()) != nil {
		t.Fatal("no tasks should give nil")
	}
	// 권한 등으로 읽지 못한 thread는 세지 못한 수로 남긴다. 디렉터리를 stat 파일 자리에 두어 읽기 실패를 만든다.
	if err := os.MkdirAll(filepath.Join(root, "900/task/900/stat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := readLinuxThreadStates(root); got.Unread != 1 || got.Counts["D"] != 2 {
		t.Fatalf("unreadable thread = %+v", got)
	}
}

func TestLinuxProcHidesPIDs(t *testing.T) {
	root := t.TempDir()
	for name, want := range map[string]bool{
		"proc /proc proc rw,nosuid,nodev,noexec,relatime,hidepid=2 0 0\n":      true,
		"proc /proc proc rw,relatime,hidepid=invisible 0 0\n":                  true,
		"proc /proc proc rw,relatime,hidepid=0 0 0\n":                          false,
		"proc /proc proc rw,nosuid,nodev,noexec,relatime 0 0\n":                false,
		"proc /var/lib/x/proc proc rw,hidepid=2 0 0\nproc /proc proc rw 0 0\n": false,
	} {
		path := filepath.Join(root, "mounts")
		if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := linuxProcHidesPIDs(path); got != want {
			t.Fatalf("%q = %v, want %v", name, got, want)
		}
	}
	if linuxProcHidesPIDs(filepath.Join(root, "missing")) {
		t.Fatal("unreadable mounts should not mean hidden")
	}
}

func TestReadLinuxTCPConnectionsCountsStatesAndInboundByPort(t *testing.T) {
	root := t.TempDir()
	header := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	row := func(sl int, local, remote, state string) string {
		return fmt.Sprintf("%4d: %s %s %s 00000000:00000000 00:00000000 00000000     0        0 %d 1 0000000000000000 100 0 0 10 0\n", sl, local, remote, state, 1000+sl)
	}
	// 22를 대기하고 한 연결을 받았다. 40000에서 443으로 나간 연결은 대기 포트가 아니라서 받은 연결이 아니다.
	tcp := header + row(0, "00000000:0016", "00000000:0000", "0A") +
		row(1, "0A00000A:0016", "0B00000A:D431", "01") +
		row(2, "0A00000A:9C40", "0C00000A:01BB", "01") +
		row(3, "0A00000A:9C41", "0C00000A:01BB", "06") +
		row(4, "0A00000A:9C42", "0C00000A:01BB", "08")
	v6 := "00000000000000000000000000000000"
	peer := "0000000000000000FFFF00000B00000A"
	tcp6 := header + row(0, v6+":1F90", v6+":0000", "0A") +
		row(1, v6+":1F90", peer+":D432", "01") +
		row(2, v6+":1F90", peer+":D433", "01")
	for name, value := range map[string]string{"tcp": tcp, "tcp6": tcp6} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := readLinuxTCPConnections(root)
	want := &infoTCPConnections{
		States:  map[string]int{"established": 4, "time-wait": 1, "close-wait": 1},
		Inbound: map[int]int{22: 1, 8080: 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if readLinuxTCPConnections(filepath.Join(root, "missing")) != nil {
		t.Fatal("두 파일을 모두 읽지 못하면 nil이어야 한다")
	}
}

func TestReadLinuxKernelLimits(t *testing.T) {
	root := t.TempDir()
	for path, value := range map[string]string{
		"sys/kernel/pid_max": "294912\n", "sys/kernel/threads-max": "4120822\n",
		"sys/fs/inotify/max_user_watches": "8192\n", "sys/vm/max_map_count": "65530\n",
		"loadavg": "1.66 1.39 1.47 2/1981 202056\n",
	} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	limits := readLinuxKernelLimits(root)
	if limits == nil || *limits.Tasks != 1981 || *limits.PIDMax != 294912 || *limits.ThreadsMax != 4120822 || *limits.InotifyWatches != 8192 || *limits.MaxMapCount != 65530 {
		t.Fatalf("limits = %+v", limits)
	}
	if limits.InotifyInstances != nil {
		t.Fatal("없는 파일의 값을 채웠다")
	}
	if readLinuxKernelLimits(filepath.Join(root, "missing")) != nil {
		t.Fatal("하나도 읽지 못하면 nil이어야 한다")
	}
}

func TestReadLinuxSystemDetails(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 소켓 둘에 코어 둘씩, 코어마다 thread 둘이다. cpu8은 offline이라 topology가 없다.
	for cpu := 0; cpu < 8; cpu++ {
		write(fmt.Sprintf("sys/devices/system/cpu/cpu%d/topology/physical_package_id", cpu), fmt.Sprint(cpu/4))
		write(fmt.Sprintf("sys/devices/system/cpu/cpu%d/topology/core_id", cpu), fmt.Sprint(cpu%2))
	}
	if err := os.MkdirAll(filepath.Join(root, "sys/devices/system/cpu/cpu8"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"node0", "node1"} {
		if err := os.MkdirAll(filepath.Join(root, "sys/devices/system/node", node), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("sys/devices/system/cpu/cpu0/cpufreq/scaling_governor", "performance\n")
	write("sys/class/dmi/id/bios_vendor", "Dell Inc.\n")
	write("sys/class/dmi/id/bios_version", "2.22.2\n")
	write("sys/class/dmi/id/bios_date", "09/12/2024\n")
	write("sys/module/apparmor/parameters/enabled", "Y\n")
	write("proc/sys/kernel/tainted", "536870912\n")
	write("proc/cpuinfo", "processor\t: 0\nflags\t\t: fpu sse2 svm lm\n\nprocessor\t: 1\nflags\t\t: fpu sse2 vmx\n")
	got := readLinuxSystemDetails(root)
	taint := uint64(536870912)
	want := &infoSystemDetails{Sockets: 2, Cores: 4, Threads: 8, NUMANodes: 2, Virtualization: "AMD-V", Governor: "performance",
		Firmware: "Dell Inc. 2.22.2 (09/12/2024)", Security: "AppArmor enabled", Taint: &taint}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	write("sys/fs/selinux/enforce", "0\n")
	if got := readLinuxSystemDetails(root).Security; got != "SELinux permissive" {
		t.Fatalf("SELinux가 AppArmor보다 먼저여야 한다: %q", got)
	}
	// SELinux·AppArmor 파일로 정하지 못하면 커널의 LSM 목록을 본다. 목록이 없으면(3.10 커널) 모르므로 비워 둔다.
	bare := t.TempDir()
	if got := readLinuxSystemDetails(bare).Security; got != "" {
		t.Fatalf("no LSM list = %q", got)
	}
	for list, want := range map[string]string{
		"lockdown,capability,landlock,yama,bpf": "none",
		"capability,smack":                      "Smack",
		"capability,tomoyo":                     "TOMOYO",
		// 목록에는 있는데 상태 파일을 읽지 못한 경우다.
		"lockdown,capability,landlock,yama,apparmor": "AppArmor",
	} {
		if got := linuxSecurityFromLSMList(list); got != want {
			t.Fatalf("%s = %q, want %q", list, got, want)
		}
	}
	if err := os.MkdirAll(filepath.Join(bare, "sys/kernel/security"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bare, "sys/kernel/security/lsm"), []byte("capability,yama"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readLinuxSystemDetails(bare).Security; got != "none" {
		t.Fatalf("LSM list without a major module = %q", got)
	}
}

func TestNVMeAdminCommandMatchesTheKernelLayout(t *testing.T) {
	// ioctl 번호 0xC0484E41의 0x48이 struct nvme_admin_cmd의 크기다.
	if size := unsafe.Sizeof(nvmeAdminCommand{}); size != 0x48 {
		t.Fatalf("size = %d", size)
	}
	for block, want := range map[string]string{"nvme0n1": "nvme0", "nvme12n3": "nvme12", "nvme0n1p1": "", "sda": "", "nvme0": ""} {
		if got := linuxNVMeController(block); got != want {
			t.Fatalf("%s: got %q, want %q", block, got, want)
		}
	}
}

// 섹션을 고르면 다른 섹션의 상세 신호는 읽지 않는다. 스레드 순회와 소켓 열거가 disk만 보려는 호출에서 돌면 안 된다.
func TestCollectInfoSignalsReadsOnlyTheChosenSections(t *testing.T) {
	only := func(section string) func(string) bool { return func(name string) bool { return name == section } }
	disk := collectInfoSignals(true, only("disk"))
	if disk.Interfaces != nil || disk.Bonds != nil || disk.IPv6Default != "" || disk.ThreadStates != nil || disk.TCP != nil ||
		disk.KernelLimits != nil || disk.System != nil || disk.FileHandles != nil {
		t.Fatalf("disk only read other sections: %+v", disk)
	}
	if process := collectInfoSignals(true, only("process")); process.ThreadStates == nil || process.TCP != nil || process.System != nil {
		t.Fatalf("process: threads %v, tcp %v, system %v", process.ThreadStates, process.TCP, process.System)
	}
	if system := collectInfoSignals(true, only("system")); system.System == nil || system.FileHandles == nil || system.ThreadStates != nil {
		t.Fatalf("system: system %v, files %v, threads %v", system.System, system.FileHandles, system.ThreadStates)
	}
}
