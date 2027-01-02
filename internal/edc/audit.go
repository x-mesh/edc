package edc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// audit는 호스트의 설정과 노출 상태를 읽기만 하는 점검이다. 설정을 바꾸지 않고 네트워크로 나가지 않는다.
// CVE 대조나 파일 시스템 전체 스캔은 하지 않는다. 몇 초 안에 끝나고 판정 근거를 보일 수 있는 항목만 둔다.

// errAuditNeedsRoot는 root가 아니라 읽지 않은 원천이다. 확인하지 못한 항목을 통과로 보이지 않게 skip으로 둔다.
var errAuditNeedsRoot = errors.New("needs root")

// errAuditNoFirewallTool은 nft와 iptables-save가 모두 없어서 방화벽 규칙을 읽지 못한 경우다.
var errAuditNoFirewallTool = errors.New("no firewall tool")

// auditSensitivePorts는 인터넷에 열려 있으면 거의 언제나 사고가 되는 포트다. 인증이 없거나 약한 기본값으로 배포되는 서비스다.
var auditSensitivePorts = map[int]string{
	111:   "rpcbind",
	139:   "netbios",
	445:   "smb",
	2049:  "nfs",
	2181:  "zookeeper",
	2375:  "docker",
	2376:  "docker-tls",
	2379:  "etcd",
	3306:  "mysql",
	3389:  "rdp",
	4369:  "epmd",
	5432:  "postgres",
	5672:  "amqp",
	5900:  "vnc",
	5984:  "couchdb",
	6379:  "redis",
	8086:  "influxdb",
	8500:  "consul",
	9042:  "cassandra",
	9092:  "kafka",
	9200:  "elasticsearch",
	10250: "kubelet",
	11211: "memcached",
	15672: "rabbitmq",
	27017: "mongodb",
}

// auditDefaultPath는 sudo의 secure_path와 배포판 root PATH가 공통으로 쓰는 값이다. root가 아닐 때는 이 경로만 본다.
const auditDefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// auditSysctl은 권장 값과 비교할 커널 설정이다. ok가 거짓이면 WARN이다. 배포판과 용도에 따라 다를 수 있어 FAIL로 두지 않는다.
type auditSysctlRule struct {
	name string
	want string
	ok   func(int) bool
}

var auditSysctlRules = []auditSysctlRule{
	{"kernel.randomize_va_space", "2", func(v int) bool { return v >= 2 }},
	{"kernel.kptr_restrict", ">=1", func(v int) bool { return v >= 1 }},
	{"kernel.dmesg_restrict", "1", func(v int) bool { return v >= 1 }},
	{"kernel.yama.ptrace_scope", ">=1", func(v int) bool { return v >= 1 }},
	{"kernel.unprivileged_bpf_disabled", ">=1", func(v int) bool { return v >= 1 }},
	// Ubuntu는 apport 때문에 2를 쓴다. 2는 root만 읽는 dump라 안전하고, 1만 setuid 프로그램의 메모리를 사용자에게 남긴다.
	{"fs.suid_dumpable", "0 or 2", func(v int) bool { return v != 1 }},
	{"fs.protected_symlinks", "1", func(v int) bool { return v >= 1 }},
	{"fs.protected_hardlinks", "1", func(v int) bool { return v >= 1 }},
	{"fs.protected_fifos", ">=1", func(v int) bool { return v >= 1 }},
	{"fs.protected_regular", ">=1", func(v int) bool { return v >= 1 }},
	{"net.ipv4.conf.all.accept_redirects", "0", func(v int) bool { return v == 0 }},
	{"net.ipv4.conf.all.accept_source_route", "0", func(v int) bool { return v == 0 }},
	{"net.ipv4.tcp_syncookies", ">=1", func(v int) bool { return v >= 1 }},
	{"kernel.perf_event_paranoid", ">=2", func(v int) bool { return v >= 2 }},
	// kernel.kexec_load_disabled, kernel.unprivileged_userns_clone, net.ipv4.conf.all.rp_filter, kernel.sysrq는 배포판 기본값이 권장 값과 달라 기본 호스트도 WARN이 되므로 넣지 않는다.
}

// auditSensitiveFile은 mode에서 허용하지 않는 bit다.
type auditSensitiveFile struct {
	path string
	deny fs.FileMode
}

var auditSensitiveFiles = []auditSensitiveFile{
	{"/etc/shadow", 0o006},
	{"/etc/gshadow", 0o006},
	{"/etc/passwd", 0o002},
	{"/etc/group", 0o002},
	{"/etc/sudoers", 0o002},
	// docker.sock에 쓸 수 있으면 누구나 호스트 root다.
	{"/var/run/docker.sock", 0o002},
}

// auditSysctlSourcePaths는 sysctl 설정을 두는 경로다. 호스트마다 일부만 있다.
var auditSysctlSourcePaths = []string{"/etc/sysctl.conf", "/etc/sysctl.d", "/usr/lib/sysctl.d", "/run/sysctl.d"}

// auditContainerMarkers가 있으면 IP forwarding이 켜진 것이 정상이다. container network가 forwarding을 쓴다.
var auditContainerMarkers = []struct{ path, name string }{
	{"/var/run/docker.sock", "docker"},
	{"/run/containerd/containerd.sock", "containerd"},
	{"/var/lib/kubelet", "kubelet"},
	{"/etc/rancher/k3s", "k3s"},
	{"/var/run/libvirt", "libvirt"},
}

// auditSources는 점검이 읽는 원천이다. 테스트는 root를 임시 디렉터리로 바꾸고 함수들을 가짜로 넣는다.
type auditSources struct {
	root     string
	euid     int
	path     string
	listen   func() ([]listenSocket, error)
	firewall func(context.Context) (auditFirewall, error)
	owner    func(fs.FileInfo) (uint32, bool)
	// ctime은 inode가 바뀐 시각이다. mtime은 touch로 되돌릴 수 있지만 ctime은 root도 시계를 바꾸지 않고는 되돌리지 못한다. nil이면 mtime만 쓴다.
	ctime func(fs.FileInfo) (time.Time, bool)
	// container는 edc가 도는 container runtime이다. 비어 있으면 ctr.* 점검을 하지 않는다.
	container string
	// journal은 systemd-logind와 sshd의 journal 항목을 읽는다. nil이면 journal을 쓰지 않는다.
	journal func(ctx context.Context, since time.Time) ([]auditJournalEntry, bool, error)
	// interfaceAddrs는 이 호스트의 인터페이스 주소다. nil이면 loopback만 이 호스트의 출발지로 본다.
	interfaceAddrs func() ([]netip.Addr, error)
	// tcpConnected는 연결된 TCP 소켓이다. nil이면 로그인의 상대 process를 찾지 않는다.
	tcpConnected func() ([]auditTCPSocket, error)
	// containers는 docker의 실행 중인 container 설정이다. nil이면 container를 보지 않는다.
	containers func(context.Context) ([]auditContainer, error)
	// pid는 edc 자신이다. 내려받은 edc를 /tmp에서 실행하면 proc.unusual_exe가 자기를 잡는다.
	pid int
	// fileCapability는 파일에 security.capability xattr이 있는지 읽는다. nil이면 setuid와 setgid bit만 본다.
	fileCapability func(path string) (bool, error)
	// rpmOwner는 파일을 가진 rpm 패키지 이름이다. 어느 패키지에도 없으면 이름이 비고 오류도 없다. nil이면 rpm 호스트에서 소속을 묻지 않는다.
	rpmOwner func(path string) (string, error)

	// accounts가 비어 있으면 /etc/passwd와 nsswitch.conf를 읽는다. macOS는 계정을 Directory Services에 두어 /etc/passwd에 사용자 계정이 없다.
	accounts auditAccountSource
	// ipForward가 nil이면 /proc/sys/net/ipv4/ip_forward를 읽는다. ipForwardName은 근거에 적는 설정 이름이다.
	ipForward     func() (string, error)
	ipForwardName string
	// listenPartial이면 listen이 다른 사용자 process의 소켓을 빠뜨린다. macOS libproc은 root가 아니면 남의 fd를 읽지 못한다.
	listenPartial bool
	// firewallAsUser면 root가 아니어도 firewall을 부른다. 그 함수가 읽지 못한 부분을 errAuditNeedsRoot로 알린다.
	firewallAsUser bool
	// firewallSource는 방화벽을 읽지 못했을 때 적는 원천 이름이다. 비어 있으면 nft/iptables-save다.
	firewallSource string
	// vmContainers면 컨테이너 런타임이 VM 안에서 돈다. 호스트의 IP forwarding을 런타임 표식으로 설명하지 않는다.
	vmContainers bool
	// unsupported는 이 OS에서 읽을 원천이 없는 점검이다. 결과를 판정하지 않고 skip으로 둔다.
	unsupported []string
	// persistPaths는 persist.changed가 읽는 위치다. nil이면 Linux 위치를 읽고 dpkg로 패키지 업그레이드가 바꾼 파일을 거른다.
	persistPaths *auditPersistPaths
	// launchdProgram은 launchd plist가 실행하는 프로그램이다. nil이거나 읽지 못하면 근거에 프로그램을 적지 않는다.
	launchdProgram func(path string) (string, error)
	// macTool은 csrutil과 spctl을 실행한다. nil이면 mac.* 점검을 하지 않는다.
	macTool func(ctx context.Context, name string, args ...string) (string, string, error)
}

type auditAccountSource struct {
	// label은 skip 사유에 적는 계정 원천이다.
	label    string
	read     func() ([]auditPasswd, error)
	external func() string
	// externalKey는 external이 찾은 계정 원천을 알리는 메시지다.
	externalKey string
	// loginUID 미만의 UID는 서비스 계정이다. Linux 배포판은 1000부터, macOS는 501부터 사용자에게 준다.
	loginUID int
}

func (sources auditSources) accountSource() auditAccountSource {
	if sources.accounts.read != nil {
		return sources.accounts
	}
	return auditAccountSource{
		label:       "/etc/passwd",
		read:        func() ([]auditPasswd, error) { return readAuditPasswd(sources.file("/etc/passwd")) },
		external:    func() string { return readAuditExternalAccounts(sources.file("/etc/nsswitch.conf")) },
		externalKey: "audit.account.external",
		loginUID:    1000,
	}
}

// loginAccount는 root와 사람에게 준 계정이다. 서비스 계정은 홈의 key와 history를 보지 않는다.
func (sources auditSources) loginAccount(entry auditPasswd) bool {
	return entry.UID == 0 || entry.UID >= sources.accountSource().loginUID
}

type auditFirewall struct {
	Tool string
	// Chains는 input hook에 걸린 filter chain의 수다. 0이면 들어오는 트래픽을 거르는 규칙이 없다.
	Chains, Rules int
	// Drops는 따로 허용하지 않은 포트로 오는 IPv4 연결을 버리는지다. 규칙의 순서대로 보고, 정하는 규칙이 없으면 기본 정책을 따른다.
	Drops bool
	// V6는 IPv6 input만 따로 본 값이다. nft의 ip6·inet 표, 또는 ip6tables-save다. IPv4만 막고 IPv6를 열어 두는 일이 흔하다.
	// V6Known이 false면 IPv6 규칙을 읽지 못했다.
	V6Known           bool
	V6Chains, V6Rules int
	V6Drops           bool
	// ALF면 macOS Application Firewall을 읽었다. ALFState는 socketfilterfw의 globalstate이고 Detail은 읽은 값이다.
	ALF      bool
	ALFState int
	Detail   string
	// PFBlocks는 최상위 pf의 들어오는 block 규칙 수, PFAnchored는 anchor 안의 조건 없는 규칙 수다. PFUnknown이면 그 규칙 때문에 pf가 막는지 판정하지 않았다.
	PFBlocks, PFAnchored int
	PFUnknown            bool
}

type auditFile struct {
	Path string
	Mode fs.FileMode
	// BadOwner는 파일 주인이 계정 자신도 root도 아닌 경우다.
	BadOwner bool
	// Keys는 AuthorizedKeysFile에 해당하는 파일이다. User, ModTime, ChangeTime은 ~/.ssh 경로에만 채운다.
	Keys                bool
	User                string
	ModTime, ChangeTime time.Time
}

type auditPasswd struct {
	Name     string
	UID, GID int
	Home     string
	Shell    string
}

type auditFacts struct {
	Root bool
	Now  time.Time

	Listen    []listenSocket
	ListenErr error
	// ListenPartial이면 Listen에 다른 사용자 process의 소켓이 빠져 있다. 찾지 못한 것을 열린 포트가 없다고 보지 않는다.
	ListenPartial bool
	Firewall      auditFirewall
	// FirewallErr가 있으면 방화벽을 모른다는 뜻이다. 막는다고도 열려 있다고도 판정하지 않는다.
	FirewallErr    error
	FirewallSource string
	IPForward      string
	IPForwardName  string
	IPForwardErr   error
	ContainerHost  string
	VMContainers   bool

	SSHD       sshdConfig
	SSHDErr    error
	SSHDPath   string
	KeyFiles   []auditFile
	KeySkipped int

	Passwd       []auditPasswd
	PasswdErr    error
	PasswdSource string
	// ExternalAccounts는 계정 원천 밖에서 계정을 가져오는 곳이다(nsswitch.conf의 sss, Directory Services의 LDAP 노드). 그 계정은 판정하지 않는다.
	ExternalAccounts    string
	ExternalAccountsKey string
	EmptyPass           []string
	ShadowErr           error
	Sudo                []string
	SudoErr             error
	SudoCommands        []auditSudoCommand
	SudoUnknownAlias    int
	RootGroups          map[string][]string
	GroupErr            error

	Logins     auditLoginRecords
	LoginErr   error
	Lastlog    map[int]auditLastlog
	LastlogErr error
	History    auditHistory
	// Journal은 로그인 세션의 끝과 pty가 없는 ssh 접속을 찾는 원천이다. JournalLimited면 범위의 앞부분을 읽지 않았다.
	Journal        []auditJournalEntry
	JournalErr     error
	JournalLimited bool
	NoTTY          []auditNoTTY
	// JournalRead는 journal을 실제로 읽었다는 표시다. 읽지 않았는데 Accepted가 없는 것을 통과로 보지 않게 한다. JournalSince는 읽은 범위의 시작이다.
	JournalRead  bool
	JournalSince time.Time
	// Accepted는 wtmp를 읽지 못해도 채운다. LocalSource는 그 가운데 출발지가 이 호스트인 로그인이고 JournalRead일 때만 채운다.
	Accepted    []auditAccepted
	LocalSource auditLocalSource
	// Joined면 wtmp 세션의 SSHD를 채웠다. AcceptedSince는 읽은 sshd 기록의 시작이다.
	Joined        bool
	AcceptedSince time.Time
	// JoinedByTime은 PID가 맞지 않아 사용자, 출발지, 시각으로 짝지은 로그인 수다. OpenSSH 9.8 미만은 wtmp에 shell의 PID를 남긴다.
	// Unjoinable은 그렇게도 하나도 맞지 않아 짝짓지 않은 것이다.
	JoinedByTime int
	// JoinedByConnection은 같은 사용자·출발지의 열린 연결에서 연 터미널로 보고 짝지은 로그인 수다(ControlMaster, OpenSSH 9.8 미만).
	JoinedByConnection int
	Unjoinable         bool
	Processes          auditProcesses
	Backdoor           auditBackdoor
	Persist            auditPersist
	Containers         []auditContainer
	// ContainersErr가 fs.ErrNotExist면 docker socket이 없는 호스트다.
	ContainersErr error
	Containerd    auditContainerd
	// Addrs는 이 호스트의 인터페이스 주소다. IPv6 방화벽 공백을 판정할 때 공인 IPv6가 있는지 본다.
	Addrs     []netip.Addr
	AddrsErr  error
	Taint     auditTaint
	LSM       auditLSM
	PkgVerify auditPkgVerify
	SUID      auditSUID
	RootExec  auditRootExec

	Sensitive []auditFile
	PathDirs  []string
	PathBad   []string
	// PathDetails는 PathBad마다 mode와 주인, 또는 상대 경로라는 이유다.
	PathDetails []string

	Sysctl map[string]string
	// SysctlSources는 auditSysctlSourcePaths 가운데 이 호스트에 있는 경로다.
	SysctlSources []string

	// AllowPorts는 설정에서 열어 두기로 한 포트다. net.exposed 판정에서 빼고 따로 알린다.
	AllowPorts []int

	// Mac은 macOS에서만 채운다. 있을 때만 mac.* 점검을 한다.
	Mac *auditMac

	Container     string
	EUID          int
	CapEff        uint64
	CapLast       int
	CapSource     string
	CapErr        error
	DockerSock    string
	DockerSockAt  string
	DockerSockErr error
	PIDNS         string
	PIDNSErr      error
	HostNet       bool
	NetSource     string
	NetErr        error
}

func runAudit(args []string, version string) int {
	options := configuredCommon(15 * time.Second)
	set := newFlagSet("audit")
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("cli.usage", "edc audit [options]"))
		return 2
	}
	started := time.Now()
	ctx, cancel, deadline := probeContext(options.timeout)
	defer cancel()
	defer deadline()
	sources, ok := hostAuditSources()
	if !ok {
		return emit(options, buildReport(version, started, nil, []Result{unsupported("audit", T("audit.skip.linux_only"))}, options.redact))
	}
	// journal과 /proc를 읽는 동안 바쁜 호스트에서는 몇 초 걸린다. 화면이 멈춘 것처럼 보이지 않게 대기 줄을 그린다.
	stopPending := func() {}
	if options.jsonPath == "" && liveTerminal() {
		stopPending = startPendingLine(os.Stdout, "audit", true, probeLiveDelay)
	}
	facts := collectAuditFacts(ctx, sources)
	stopPending()
	for _, id := range activeConfig.Audit.Accept {
		if moved, ok := auditRemovedIDs[id]; ok {
			fmt.Fprintln(os.Stderr, T("audit.removed_accept", id, moved))
		}
	}
	facts.AllowPorts = activeConfig.Audit.AllowPorts
	results := applyAuditAccept(markAuditUnsupported(evaluateAudit(facts), sources.unsupported), activeConfig.Audit.Accept)
	return emit(options, buildReport(version, started, nil, results, options.redact))
}

// markAuditUnsupported는 이 OS에서 원천이 없는 점검의 판정을 지운다. Linux 경로가 없어 생긴 판정은 그 OS의 상태가 아니다.
func markAuditUnsupported(results []Result, ids []string) []Result {
	for index, result := range results {
		if slices.Contains(ids, strings.TrimPrefix(result.Probe, "audit.")) {
			results[index] = auditResult(strings.TrimPrefix(result.Probe, "audit."), StatusSkip, T("audit.skip.unsupported_os"))
		}
	}
	return results
}

func (facts auditFacts) passwdSource() string { return cmp.Or(facts.PasswdSource, "/etc/passwd") }

func (facts auditFacts) externalAccountsWarning() string {
	return T(cmp.Or(facts.ExternalAccountsKey, "audit.account.external"), facts.ExternalAccounts)
}

// auditCheckIDs는 evaluateAudit가 돌려줄 수 있는 모든 id다. 설정의 accept에 오타가 있으면 이 목록으로 거른다.
var auditCheckIDs = []string{
	"net.exposed", "net.firewall", "net.ipv6_open", "net.ip_forward", "net.reverse_tunnel",
	"ssh.root_login", "ssh.password_auth", "ssh.forwarding", "ssh.key_files", "ssh.key_changed", "ssh.extra_sshd",
	"user.uid0", "user.empty_pass", "user.sudo_nopass", "user.sudo_escape", "user.root_groups",
	"login.mismatch", "login.local_source", "history.tampered", "history.disabled",
	"proc.unusual_exe", "proc.preload", "proc.socket_shell", "proc.raw_socket", "proc.remote_share",
	"persist.changed", "file.sensitive", "file.path_writable", "file.root_exec", "file.pkg_modified", "file.suid", "kernel.sysctl", "kernel.taint", "kernel.lsm",
	"docker.escape", "containerd.escape", "ctr.privileged", "ctr.docker_sock", "ctr.root_user", "ctr.host_ns",
	"mac.sip", "mac.gatekeeper",
}

func init() {
	for _, id := range auditCheckIDs {
		warnEvidenceProbes["audit."+id] = true
		richDetailRenderers["audit."+id] = richAuditEvidence
	}
}

// audit 근거는 찾은 것과 edc의 설명을 줄로 나눈다. 들여 쓰지 않은 줄은 찾은 항목, auditDetailPrefix로 시작하는 줄은 그 항목에서
// 읽은 값, auditNotePrefix로 시작하는 줄은 그 값이 무슨 뜻인지에 대한 설명이다. 한 줄에 섞으면 무엇이 사실이고 무엇이 해석인지 읽기 어렵다.
const (
	auditDetailPrefix = "  "
	auditNotePrefix   = "  → "
)

// auditItem은 근거의 항목 하나를 만든다. 빈 값과 빈 설명은 건너뛴다.
func auditItem(head string, details, notes []string) string {
	lines := []string{auditPrintable(head)}
	for _, detail := range details {
		if detail != "" {
			lines = append(lines, auditDetailPrefix+auditPrintable(detail))
		}
	}
	for _, note := range notes {
		if note != "" {
			lines = append(lines, auditNotePrefix+auditPrintable(note))
		}
	}
	return strings.Join(lines, "\n")
}

// auditPrintable은 제어 문자를 \n, \x1b처럼 적는다. 실행 파일 경로와 명령 인자는 그 호스트의 계정이 정하므로,
// 그대로 쓰면 줄바꿈으로 근거 줄을 꾸며 넣거나 terminal escape로 화면을 바꿀 수 있다.
func auditPrintable(value string) string {
	if !strings.ContainsFunc(value, unicode.IsControl) {
		return value
	}
	var builder strings.Builder
	for _, char := range value {
		switch {
		case char == '\n':
			builder.WriteString(`\n`)
		case char == '\t':
			builder.WriteString(`\t`)
		case char == '\r':
			builder.WriteString(`\r`)
		case unicode.IsControl(char) && char <= 0xff:
			fmt.Fprintf(&builder, `\x%02x`, char)
		default:
			builder.WriteRune(char)
		}
	}
	return builder.String()
}

// richAuditEvidence는 색을 쓸 때 audit 근거를 그린다. 항목을 굵게, 설명을 회색으로 칠해 찾은 것과 설명을 떼어 보인다.
// 들여 쓴 줄이 없는 근거는 값의 목록이라 굵게 칠하지 않는다.
func richAuditEvidence(result Result, _ int) []string {
	var lines []string
	for _, evidence := range result.Evidence {
		values := evidenceValueLines(evidence.Value)
		structured := slices.ContainsFunc(values, func(line string) bool { return strings.HasPrefix(line, auditDetailPrefix) })
		lines = append(lines, richPanelTop(evidence.Label, resultLabel(result), ""))
		for _, line := range values {
			switch {
			case strings.HasPrefix(line, auditNotePrefix):
				line = richDim(line)
			case structured && !strings.HasPrefix(line, auditDetailPrefix) && !strings.HasPrefix(line, "+"):
				line = richBold(line)
			}
			lines = append(lines, richPanelLine(line, ""))
		}
		lines = append(lines, richPanelBottom(""))
	}
	return lines
}

// auditRemovedIDs는 audit에서 빠진 점검과 그 판정을 옮긴 곳이다. 설정의 accept에 남아 있어도 설정 오류로 보지 않고 실행할 때 알린다.
var auditRemovedIDs = map[string]string{
	"patch.reboot": "edc check (reboot)",
}

// applyAuditAccept는 받아들인 warn·fail을 skip으로 바꾼다. 결과를 지우지 않고 원래 판정을 요약과 metrics에 남긴다.
func applyAuditAccept(results []Result, accept []string) []Result {
	for index, result := range results {
		if (result.Status == StatusWarn || result.Status == StatusFail) && slices.Contains(accept, strings.TrimPrefix(result.Probe, "audit.")) {
			results[index] = acceptAuditResult(result)
		}
	}
	return results
}

func acceptAuditResult(result Result) Result {
	original := result.Status
	result.Status = StatusSkip
	result.Summary = T("audit.accepted", original, result.Summary)
	result.Error = nil
	result.Next = ""
	if result.Metrics == nil {
		result.Metrics = map[string]interface{}{}
	}
	result.Metrics["accepted"] = true
	result.Metrics["accepted_status"] = original
	return result
}

func (sources auditSources) file(path string) string { return filepath.Join(sources.root, path) }

func collectAuditFacts(ctx context.Context, sources auditSources) auditFacts {
	facts := auditFacts{Root: sources.euid == 0, Now: time.Now()}
	// docker API는 container마다 inspect를 요청해 container가 둘만 있어도 0.1초를 넘긴다. 다른 원천과 상관없어 먼저 띄우고 끝에서 받는다.
	type containerResult struct {
		containers []auditContainer
		err        error
	}
	containers := make(chan containerResult, 1)
	if sources.containers == nil {
		containers <- containerResult{err: errAuditNoSource}
	} else {
		go func() {
			found, err := sources.containers(ctx)
			containers <- containerResult{found, err}
		}()
	}
	facts.Listen, facts.ListenErr = sources.listen()
	facts.ListenPartial = sources.listenPartial
	facts.FirewallSource = sources.firewallSource
	if facts.Root || sources.firewallAsUser {
		facts.Firewall, facts.FirewallErr = sources.firewall(ctx)
	} else {
		facts.FirewallErr = errAuditNeedsRoot
	}
	facts.IPForwardName = cmp.Or(sources.ipForwardName, "net.ipv4.ip_forward")
	if sources.ipForward != nil {
		facts.IPForward, facts.IPForwardErr = sources.ipForward()
	} else {
		facts.IPForward, facts.IPForwardErr = readTrimmed(sources.file("/proc/sys/net/ipv4/ip_forward"))
	}
	facts.VMContainers = sources.vmContainers
	for _, marker := range auditContainerMarkers {
		if sources.vmContainers {
			break
		}
		if _, err := os.Stat(sources.file(marker.path)); err == nil {
			facts.ContainerHost = marker.name
			break
		}
	}

	facts.SSHDPath = "/etc/ssh/sshd_config"
	facts.SSHD, facts.SSHDErr = readSSHDConfig(sources.root, facts.SSHDPath)

	accounts := sources.accountSource()
	facts.PasswdSource, facts.ExternalAccountsKey = accounts.label, accounts.externalKey
	facts.Passwd, facts.PasswdErr = accounts.read()
	facts.ExternalAccounts = accounts.external()
	if facts.PasswdErr == nil {
		facts.KeyFiles, facts.KeySkipped = collectAuditKeyFiles(sources, facts.Passwd, auditKeyFilePatterns(facts.SSHD))
	}
	facts.EmptyPass, facts.ShadowErr = readAuditEmptyPasswords(sources.file("/etc/shadow"))
	sudoers, sudoErr := readSudoers(sources.root)
	facts.Sudo, facts.SudoCommands, facts.SudoUnknownAlias, facts.SudoErr = sudoers.NoPasswdAll, sudoers.Commands, sudoers.UnknownAlias, sudoErr
	facts.RootGroups, facts.GroupErr = readAuditRootGroups(sources.file("/etc/group"), facts.Passwd)
	facts.Logins, facts.LoginErr = readAuditLogins(sources)
	collectAuditJournal(ctx, sources, &facts)
	collectAuditLocalSource(sources, &facts)
	if facts.PasswdErr == nil {
		uids := make([]int, 0, len(facts.Passwd))
		for _, entry := range facts.Passwd {
			uids = append(uids, entry.UID)
		}
		facts.Lastlog, facts.LastlogErr = readAuditLastlog(sources, uids)
		facts.History = collectAuditHistory(sources, facts.Passwd)
	}

	for _, file := range auditSensitiveFiles {
		info, err := os.Stat(sources.file(file.path))
		if err != nil {
			continue
		}
		facts.Sensitive = append(facts.Sensitive, auditFile{Path: file.path, Mode: info.Mode().Perm() & file.deny})
	}
	facts.PathDirs, facts.PathBad, facts.PathDetails = auditPathEntries(sources)
	facts.Processes = collectAuditProcesses(sources)
	collectAuditBackdoor(sources, &facts)
	collectAuditPersist(sources, &facts)
	if sources.interfaceAddrs == nil {
		facts.AddrsErr = errAuditNoSource
	} else {
		facts.Addrs, facts.AddrsErr = sources.interfaceAddrs()
	}
	collectAuditTaint(sources, &facts)
	collectAuditLSM(sources, &facts)
	collectAuditPkgVerify(sources, &facts)
	collectAuditSUID(sources, &facts, auditSUIDDirLimit)
	collectAuditRootExec(sources, &facts)
	collectAuditContainerd(sources, &facts)

	facts.Sysctl = map[string]string{}
	for _, rule := range auditSysctlRules {
		if value, err := readTrimmed(sources.file("/proc/sys/" + strings.ReplaceAll(rule.name, ".", "/"))); err == nil {
			facts.Sysctl[rule.name] = value
		}
	}
	for _, path := range auditSysctlSourcePaths {
		if _, err := os.Stat(sources.file(path)); err == nil {
			facts.SysctlSources = append(facts.SysctlSources, path)
		}
	}

	if sources.container != "" {
		collectAuditContainer(sources, &facts)
	}
	if sources.macTool != nil {
		facts.Mac = collectAuditMac(ctx, sources.macTool)
	}
	result := <-containers
	facts.Containers, facts.ContainersErr = result.containers, result.err
	return facts
}

// auditHostPIDNamespace는 커널이 처음 만든 PID namespace의 inode다(PROC_PID_INIT_INO). 커널마다 고정된 값이라 이 값이면 호스트의 PID namespace다.
const auditHostPIDNamespace = "pid:[4026531836]"

var auditDockerSockets = []string{"/var/run/docker.sock", "/run/docker.sock"}

func collectAuditContainer(sources auditSources, facts *auditFacts) {
	facts.Container = sources.container
	facts.EUID = sources.euid
	facts.CapEff, facts.CapLast, facts.CapSource, facts.CapErr = readAuditCaps(sources)
	for _, path := range auditDockerSockets {
		info, err := os.Stat(sources.file(path))
		if err == nil && info.Mode()&fs.ModeSocket != 0 {
			facts.DockerSock, facts.DockerSockAt, facts.DockerSockErr = path, "", nil
			break
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) && facts.DockerSockErr == nil {
			facts.DockerSockAt, facts.DockerSockErr = path, err
		}
	}
	facts.PIDNS, facts.PIDNSErr = readAuditNamespace(sources, "/proc/self/ns/pid", "pid")
	// container 자신의 PID namespace에서는 /proc/1이 container의 init이라 net namespace가 언제나 같다. 호스트 PID namespace일 때만 /proc/1이 호스트 init이다.
	if facts.PIDNSErr == nil && facts.PIDNS == auditHostPIDNamespace {
		self, err := readAuditNamespace(sources, "/proc/self/ns/net", "net")
		if err != nil {
			facts.NetSource, facts.NetErr = "/proc/self/ns/net", err
			return
		}
		initNet, err := readAuditNamespace(sources, "/proc/1/ns/net", "net")
		if err != nil {
			facts.NetSource, facts.NetErr = "/proc/1/ns/net", err
			return
		}
		facts.HostNet = self == initNet
	}
}

// readAuditCaps는 CapEff와 cap_last_cap을 읽는다. 둘 중 하나라도 읽지 못하면 CapBnd 같은 다른 값으로 대신하지 않는다.
func readAuditCaps(sources auditSources) (uint64, int, string, error) {
	const status, lastCap = "/proc/self/status", "/proc/sys/kernel/cap_last_cap"
	data, err := os.ReadFile(sources.file(status))
	if err != nil {
		return 0, 0, status, err
	}
	capEff, found := uint64(0), false
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || key != "CapEff" {
			continue
		}
		if capEff, err = strconv.ParseUint(strings.TrimSpace(value), 16, 64); err != nil {
			return 0, 0, status, fmt.Errorf("CapEff %q is not hex", strings.TrimSpace(value))
		}
		found = true
		break
	}
	if !found {
		return 0, 0, status, errors.New("no CapEff line")
	}
	text, err := readTrimmed(sources.file(lastCap))
	if err != nil {
		return 0, 0, lastCap, err
	}
	last, err := strconv.Atoi(text)
	if err != nil || last < 0 || last > 63 {
		return 0, 0, lastCap, fmt.Errorf("%q is not in 0..63", text)
	}
	return capEff, last, "", nil
}

func readAuditNamespace(sources auditSources, path, kind string) (string, error) {
	link, err := os.Readlink(sources.file(path))
	if err != nil {
		return "", err
	}
	inode, found := strings.CutPrefix(link, kind+":[")
	inode, closed := strings.CutSuffix(inode, "]")
	if _, err := strconv.ParseUint(inode, 10, 64); !found || !closed || err != nil {
		return "", fmt.Errorf("unexpected link %q", link)
	}
	return link, nil
}

func readTrimmed(path string) (string, error) {
	data, err := os.ReadFile(path)
	return strings.TrimSpace(string(data)), err
}

func uniqueFields(text string) []string {
	var values []string
	for _, field := range strings.Fields(text) {
		if !slices.Contains(values, field) {
			values = append(values, field)
		}
	}
	return values
}

func readAuditPasswd(path string) ([]auditPasswd, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []auditPasswd
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 7 {
			continue
		}
		uid, uidErr := strconv.Atoi(fields[2])
		gid, gidErr := strconv.Atoi(fields[3])
		if uidErr != nil || gidErr != nil {
			continue
		}
		entries = append(entries, auditPasswd{Name: fields[0], UID: uid, GID: gid, Home: fields[5], Shell: fields[6]})
	}
	return entries, nil
}

// auditExternalAccountSources는 /etc/passwd 밖에서 계정을 가져오는 NSS 모듈이다. systemd는 DynamicUser 같은 서비스 계정만 준다.
var auditExternalAccountSources = []string{"sss", "ldap", "winbind", "nis", "nisplus", "hesiod"}

// readAuditExternalAccounts는 계정 목록을 받지 않는다. SSSD는 기본으로 목록 조회(enumerate)를 막아 getent passwd로도 모든 계정을 얻지 못한다.
func readAuditExternalAccounts(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		name, services, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || strings.TrimSpace(name) != "passwd" {
			continue
		}
		var external []string
		for _, service := range strings.Fields(services) {
			if slices.Contains(auditExternalAccountSources, service) {
				external = append(external, service)
			}
		}
		return strings.Join(external, ", ")
	}
	return ""
}

func readAuditEmptyPasswords(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		// "!"나 "*"는 잠긴 계정이다. 빈 칸만 비밀번호 없이 로그인할 수 있다.
		if len(fields) >= 2 && fields[0] != "" && fields[1] == "" {
			names = append(names, fields[0])
		}
	}
	return names, nil
}

// readAuditRootGroups는 사실상 root 권한을 주는 그룹의 멤버를 모은다. docker 그룹은 host 디렉터리를 마운트한 컨테이너를,
// lxd 그룹은 privileged 컨테이너를 띄울 수 있다. primary group으로 속한 계정도 멤버다.
func readAuditRootGroups(path string, passwd []auditPasswd) (map[string][]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	groups := map[string][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 4 || (fields[0] != "docker" && fields[0] != "lxd") {
			continue
		}
		var members []string
		for _, member := range strings.Split(fields[3], ",") {
			if member = strings.TrimSpace(member); member != "" {
				members = append(members, member)
			}
		}
		if gid, err := strconv.Atoi(fields[2]); err == nil {
			for _, entry := range passwd {
				if entry.GID == gid && !slices.Contains(members, entry.Name) {
					members = append(members, entry.Name)
				}
			}
		}
		if len(members) > 0 {
			sort.Strings(members)
			groups[fields[0]] = members
		}
	}
	return groups, nil
}

// collectAuditKeyFiles는 로그인 계정의 ~/.ssh와 authorized_keys를 본다. 다른 사람이 쓸 수 있으면 자기 key를 넣어 그 계정으로 들어온다.
// auditDefaultKeyFiles는 AuthorizedKeysFile의 OpenSSH 기본값이다. authorized_keys2도 기본으로 읽힌다.
const auditDefaultKeyFiles = ".ssh/authorized_keys .ssh/authorized_keys2"

func auditKeyFilePatterns(config sshdConfig) []string {
	value := auditDefaultKeyFiles
	if raw, ok := config.raw["authorizedkeysfile"]; ok {
		value = raw
	}
	if strings.EqualFold(strings.TrimSpace(value), "none") {
		return nil
	}
	return strings.Fields(value)
}

// expandAuditKeyFile은 sshd_config의 %% %h %u %U를 펼친다. 상대 경로는 홈 디렉터리 기준이다.
func expandAuditKeyFile(pattern string, entry auditPasswd) string {
	path := strings.NewReplacer("%%", "%", "%h", entry.Home, "%u", entry.Name, "%U", strconv.Itoa(entry.UID)).Replace(pattern)
	if !filepath.IsAbs(path) {
		path = filepath.Join(entry.Home, path)
	}
	return filepath.Clean(path)
}

func collectAuditKeyFiles(sources auditSources, passwd []auditPasswd, patterns []string) ([]auditFile, int) {
	var files []auditFile
	skipped := 0
	// 홈을 함께 써도 %u, %U가 든 경로는 계정마다 다르다. 그래서 홈이 아니라 펼친 경로로 한 번씩만 본다.
	seenPath := map[string]bool{}
	for _, entry := range passwd {
		if !sources.loginAccount(entry) || entry.Home == "" || entry.Home == "/" {
			continue
		}
		paths := []string{filepath.Join(entry.Home, ".ssh")}
		for _, pattern := range patterns {
			paths = append(paths, expandAuditKeyFile(pattern, entry))
		}
		denied := false
		for index, path := range paths {
			if seenPath[path] {
				continue
			}
			seenPath[path] = true
			info, err := os.Stat(sources.file(path))
			// 홈의 .ssh를 읽지 못해도 /etc/ssh/authorized_keys/%u 같은 다른 경로는 읽을 수 있다.
			if errors.Is(err, fs.ErrPermission) {
				denied = true
				continue
			}
			if err != nil {
				continue
			}
			file := auditFile{Path: path, Mode: info.Mode().Perm() & 0o022, User: entry.Name, ModTime: info.ModTime(), Keys: index > 0}
			if sources.ctime != nil {
				file.ChangeTime, _ = sources.ctime(info)
			}
			if owner, ok := sources.owner(info); ok && owner != 0 && int(owner) != entry.UID {
				file.BadOwner = true
			}
			files = append(files, file)
		}
		if denied {
			skipped++
		}
	}
	return files, skipped
}

// auditPathEntries는 PATH에서 다른 사용자가 쓸 수 있는 디렉터리와 상대 경로를 찾는다. 거기에 ls 같은 이름의 파일을 두면 root가 실행한다.
func auditPathEntries(sources auditSources) ([]string, []string, []string) {
	entries := strings.Split(auditDefaultPath, ":")
	// root가 아닌 셸의 PATH는 root가 쓰는 PATH가 아니다. root로 실행할 때만 지금 PATH를 더한다.
	// PATH가 아예 없으면 빈 항목 하나로 쪼개져 현재 디렉터리로 오판한다. cron처럼 PATH 없이 실행한 경우다.
	if sources.euid == 0 && sources.path != "" {
		for _, entry := range strings.Split(sources.path, ":") {
			if !slices.Contains(entries, entry) {
				entries = append(entries, entry)
			}
		}
	}
	var checked, bad, details []string
	for _, entry := range entries {
		if !filepath.IsAbs(entry) {
			bad = append(bad, strconv.Quote(entry))
			details = append(details, strconv.Quote(entry)+"  "+T("audit.file.path_relative"))
			continue
		}
		info, err := os.Stat(sources.file(entry))
		if err != nil || !info.IsDir() {
			continue
		}
		checked = append(checked, entry)
		if info.Mode().Perm()&0o002 != 0 {
			bad = append(bad, entry)
			detail := entry + "  " + info.Mode().String()
			if sources.owner != nil {
				if uid, ok := sources.owner(info); ok {
					detail += fmt.Sprintf("  uid %d", uid)
				}
			}
			details = append(details, detail)
		}
	}
	return checked, bad, details
}

// sshdConfig는 sshd처럼 처음 나온 값을 쓴다. Match 블록은 조건부라 해석하지 않고 있었다는 사실만 남긴다.
type sshdConfig struct {
	values  map[string]string
	sources map[string]string
	// raw는 대소문자와 공백으로 나뉜 값을 그대로 둔 것이다. AuthorizedKeysFile처럼 경로를 여러 개 받는 설정에 쓴다.
	raw map[string]string
	// lines는 설정마다 나온 모든 줄이다. 첫 줄만 적용되므로, 뒤의 줄을 고쳐도 sshd는 바뀌지 않는다는 것을 근거에 보인다.
	lines map[string][]sshdLine
	Match bool
}

type sshdLine struct {
	path, value string
	number      int
}

// sshdMaxIncludeDepth는 서로를 Include하는 파일이 끝나지 않게 막는다.
const sshdMaxIncludeDepth = 16

func readSSHDConfig(root, path string) (sshdConfig, error) {
	config := sshdConfig{values: map[string]string{}, sources: map[string]string{}, raw: map[string]string{}, lines: map[string][]sshdLine{}}
	return config, config.read(root, path, 0)
}

func (config *sshdConfig) read(root, path string, depth int) error {
	if depth > sshdMaxIncludeDepth {
		return fmt.Errorf("%s: Include nests more than %d levels", path, sshdMaxIncludeDepth)
	}
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return err
	}
	for number, line := range strings.Split(string(data), "\n") {
		key, value, ok := sshdKeyword(line)
		if !ok {
			continue
		}
		switch key {
		case "match":
			// Match 아래 설정은 그 파일이 끝날 때까지 조건에 맞는 연결에만 적용된다.
			config.Match = true
			return nil
		case "include":
			for _, pattern := range strings.Fields(value) {
				if !filepath.IsAbs(pattern) {
					pattern = filepath.Join("/etc/ssh", pattern)
				}
				matches, _ := filepath.Glob(filepath.Join(root, pattern))
				sort.Strings(matches)
				for _, match := range matches {
					relative, err := filepath.Rel(root, match)
					if err != nil {
						return err
					}
					if err := config.read(root, "/"+relative, depth+1); err != nil {
						return err
					}
				}
			}
		default:
			config.lines[key] = append(config.lines[key], sshdLine{path: path, value: value, number: number + 1})
			if _, seen := config.values[key]; !seen {
				config.values[key] = strings.ToLower(strings.Fields(value)[0])
				config.raw[key] = value
				config.sources[key] = path
			}
		}
	}
	return nil
}

func sshdKeyword(line string) (string, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	index := strings.IndexAny(line, " \t=")
	if index < 0 {
		return "", "", false
	}
	key := strings.ToLower(line[:index])
	value := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line[index:]), "="))
	if value == "" {
		return "", "", false
	}
	// OpenSSH 8.7에서 ChallengeResponseAuthentication의 이름이 바뀌었다. 옛 이름도 같은 설정이다.
	if key == "challengeresponseauthentication" {
		key = "kbdinteractiveauthentication"
	}
	return key, value, true
}

// value는 설정 값과 그 출처다. 값이 없으면 OpenSSH의 기본값과 "default"를 돌려준다.
func (config sshdConfig) value(key, fallback string) (string, string) {
	if value, ok := config.values[key]; ok {
		return value, config.sources[key]
	}
	return fallback, "default"
}

// sshdSettingNames는 근거에 적는 설정의 원래 이름이다. 파서는 키를 소문자로 바꾼다.
var sshdSettingNames = map[string]string{
	"passwordauthentication":       "PasswordAuthentication",
	"kbdinteractiveauthentication": "KbdInteractiveAuthentication",
	"usepam":                       "UsePAM",
	"permitemptypasswords":         "PermitEmptyPasswords",
	"permitrootlogin":              "PermitRootLogin",
	"gatewayports":                 "GatewayPorts",
	"permittunnel":                 "PermitTunnel",
	"allowtcpforwarding":           "AllowTcpForwarding",
}

// sshdDefault는 근거에 적을 설정이다. advice는 적용되는 값이 위험할 때 붙이는 권장 값과 이유이고, 안전하면 비어 있다.
type sshdDefault struct{ key, fallback, advice string }

// auditSSHDEvidence는 설정마다 적용되는 줄과, 먼저 읽은 줄에 밀려 무시된 줄이다. 설정이 없으면 OpenSSH의 기본값을 적는다.
// 권장 값은 적용되는 줄에만 붙인다. 무시된 줄을 고쳐도 sshd는 바뀌지 않는다.
func auditSSHDEvidence(config sshdConfig, settings ...sshdDefault) Evidence {
	var lines []string
	for _, setting := range settings {
		name := sshdSettingNames[setting.key]
		occurrences := config.lines[setting.key]
		if len(occurrences) == 0 {
			lines = append(lines, auditItem(fmt.Sprintf("%s %s  %s", name, setting.fallback, T("audit.ssh.setting_default")), nil, []string{setting.advice}))
			continue
		}
		for index, at := range occurrences {
			note := setting.advice
			if index > 0 {
				note = T("audit.ssh.setting_ignored")
			}
			lines = append(lines, auditItem(fmt.Sprintf("%s %s  %s:%d", name, at.value, at.path, at.number), nil, []string{note}))
		}
	}
	return Evidence{Label: T("audit.evidence.sshd_settings"), Value: strings.Join(lines, "\n")}
}

// auditSudoCommand는 NOPASSWD가 적용되는 명령 하나다. Args가 비면 규칙에 인자를 적지 않은 것이고, sudo는 그때 어떤 인자든 허용한다.
type auditSudoCommand struct {
	File string
	Line int
	User string
	// Runas는 규칙의 "(사용자 : group)" 칸을 괄호 없이 적은 것이다. 칸이 없으면 비고, sudo는 그때 root로 실행한다.
	Runas   string
	Command string
	Args    string
}

type auditSudoers struct {
	// NoPasswdAll은 비밀번호 없이 모든 명령을 실행하게 하는 규칙을 "<파일>: <규칙>"으로 적는다.
	NoPasswdAll []string
	Commands    []auditSudoCommand
	// UnknownAlias는 펼치지 못한 Cmnd_Alias 이름을 쓴 규칙의 수다. 그 규칙의 명령은 Commands에 없다.
	UnknownAlias int

	aliases map[string][]string
	rules   []auditSudoRule
}

type auditSudoRule struct {
	file  string
	line  int
	user  string
	specs string
}

// sudoAliasMaxDepth는 Cmnd_Alias가 다른 별칭을 따라가는 깊이의 상한이다. 서로를 가리키는 별칭에서 멈추게 한다.
const sudoAliasMaxDepth = 8

// readSudoNoPasswdRules는 비밀번호 없이 모든 명령을 실행하게 하는 규칙을 찾는다. 명령을 제한한 NOPASSWD 규칙은 흔하고 위험이 작아 세지 않는다.
func readSudoNoPasswdRules(root string) ([]string, error) {
	sudoers, err := readSudoers(root)
	return sudoers.NoPasswdAll, err
}

// readSudoers는 /etc/sudoers와 include 파일을 한 번 읽는다. Cmnd_Alias는 정의가 규칙보다 뒤에 있어도 되도록 모두 읽은 뒤 펼친다.
func readSudoers(root string) (auditSudoers, error) {
	sudoers := auditSudoers{aliases: map[string][]string{}}
	err := readSudoersFile(root, "/etc/sudoers", 0, &sudoers)
	for _, rule := range sudoers.rules {
		commands, ok := sudoNoPasswdCommands(rule, sudoers.aliases)
		if !ok {
			sudoers.UnknownAlias++
			continue
		}
		sudoers.Commands = append(sudoers.Commands, commands...)
	}
	return sudoers, err
}

func readSudoersFile(root, path string, depth int, sudoers *auditSudoers) error {
	if depth > sshdMaxIncludeDepth {
		return fmt.Errorf("%s: include nests more than %d levels", path, sshdMaxIncludeDepth)
	}
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	for index := 0; index < len(lines); index++ {
		number, line := index+1, lines[index]
		for strings.HasSuffix(line, "\\") && index+1 < len(lines) {
			index++
			line = line[:len(line)-1] + " " + lines[index]
		}
		line = strings.TrimSpace(line)
		directive, target, _ := strings.Cut(line, " ")
		target = strings.TrimSpace(target)
		if target != "" && !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		switch directive {
		case "#includedir", "@includedir":
			entries, err := os.ReadDir(filepath.Join(root, target))
			if err != nil {
				continue
			}
			for _, entry := range entries {
				// sudo는 '.'이 들어가거나 '~'로 끝나는 이름을 건너뛴다. 편집기 백업과 패키지 임시 파일이다.
				if entry.IsDir() || strings.Contains(entry.Name(), ".") || strings.HasSuffix(entry.Name(), "~") {
					continue
				}
				if err := readSudoersFile(root, filepath.Join(target, entry.Name()), depth+1, sudoers); err != nil {
					return err
				}
			}
			continue
		case "#include", "@include":
			if err := readSudoersFile(root, target, depth+1, sudoers); err != nil {
				return err
			}
			continue
		}
		// "#1000 ALL=..."처럼 # 뒤에 숫자가 오면 주석이 아니라 uid로 쓴 사용자다.
		if line == "" || (strings.HasPrefix(line, "#") && !(len(line) > 1 && isDigit(line[1]))) || strings.HasPrefix(line, "Defaults") {
			continue
		}
		if sudoRunsAllWithoutPassword(line) {
			sudoers.NoPasswdAll = append(sudoers.NoPasswdAll, path+": "+line)
		}
		keyword, definitions := sudoCutField(line)
		switch keyword {
		case "Cmnd_Alias", "Cmd_Alias":
			// 정의 뒤의 '#' 주석을 떼지 않으면 주석이 마지막 명령의 인자로 읽힌다.
			readSudoCmndAliases(strings.Join(sudoSplitSpecs(definitions), ","), sudoers.aliases)
		case "User_Alias", "Host_Alias", "Runas_Alias":
		default:
			users, specs, found := strings.Cut(line, "=")
			fields := strings.Fields(users)
			if found && len(fields) >= 2 && strings.Contains(specs, "NOPASSWD:") {
				// 마지막 칸은 호스트다. 사용자 칸은 적힌 그대로 두고 User_Alias는 펼치지 않는다.
				sudoers.rules = append(sudoers.rules, auditSudoRule{file: path, line: number, user: strings.Join(fields[:len(fields)-1], " "), specs: specs})
			}
		}
	}
	return nil
}

// readSudoCmndAliases는 "NAME = cmd, cmd : NAME2 = cmd"를 읽는다. 명령 인자에도 ':'가 올 수 있어 "NAME ="이 뒤따르는 ':'만 정의를 나눈다.
func readSudoCmndAliases(definitions string, aliases map[string][]string) {
	var parts []string
	for _, part := range strings.Split(definitions, ":") {
		name, _, found := strings.Cut(part, "=")
		if len(parts) > 0 && !(found && sudoAliasName(strings.TrimSpace(name))) {
			parts[len(parts)-1] += ":" + part
			continue
		}
		parts = append(parts, part)
	}
	for _, part := range parts {
		name, value, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		var items []string
		for _, item := range strings.Split(value, ",") {
			if item = strings.TrimSpace(item); item != "" {
				items = append(items, item)
			}
		}
		aliases[strings.TrimSpace(name)] = items
	}
}

// sudoAliasName은 sudoers 별칭 이름의 형식이다. 대문자로 시작하고 대문자, 숫자, '_'만 쓴다.
func sudoAliasName(name string) bool {
	if name == "" || name == "ALL" || name[0] < 'A' || name[0] > 'Z' {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool { return !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') }) < 0
}

// sudoNoPasswdCommands는 규칙에서 NOPASSWD가 적용되는 명령을 돌려준다. 태그는 뒤따르는 명령에 이어서 적용되고 PASSWD:가 나오면 바뀐다.
// 펼치지 못한 별칭이 NOPASSWD 명령에 있으면 ok가 false이고, 그 규칙은 판정하지 않는다.
func sudoNoPasswdCommands(rule auditSudoRule, aliases map[string][]string) ([]auditSudoCommand, bool) {
	var commands []auditSudoCommand
	nopasswd := false
	runas := ""
	for _, spec := range sudoSplitSpecs(rule.specs) {
		spec = strings.TrimSpace(spec)
		// Runas 칸 "(root : wheel)"은 태그로 읽지 않게 먼저 뗀다. 태그처럼 뒤따르는 명령에도 이어서 적용된다.
		if strings.HasPrefix(spec, "(") {
			if inside, rest, found := strings.Cut(spec[1:], ")"); found {
				runas, spec = strings.TrimSpace(inside), strings.TrimSpace(rest)
			}
		}
		for {
			tag, rest, found := strings.Cut(spec, ":")
			if !found || tag == "" || strings.ToUpper(tag) != tag || strings.ContainsAny(tag, " /") {
				break
			}
			switch tag {
			case "NOPASSWD":
				nopasswd = true
			case "PASSWD":
				nopasswd = false
			}
			spec = strings.TrimSpace(rest)
		}
		spec = sudoStripDigest(spec)
		// 부정한 명령은 허용이 아니라 제외다. NOPASSWD: ALL은 user.sudo_nopass가 알린다.
		if !nopasswd || spec == "" || spec == "ALL" || strings.HasPrefix(spec, "!") {
			continue
		}
		expanded, ok := sudoExpandCommand(spec, aliases, 0)
		if !ok {
			return nil, false
		}
		for _, command := range expanded {
			// Cmnd_Alias의 명령에도 digest가 붙을 수 있다.
			name, args := sudoCutField(sudoStripDigest(command))
			if name == "" {
				continue
			}
			commands = append(commands, auditSudoCommand{File: rule.file, Line: rule.line, User: rule.user, Runas: runas, Command: name, Args: args})
		}
	}
	return commands, true
}

// sudoDigestAlgorithms는 sudoers가 명령 앞에 받는 digest의 알고리즘이다. "sha256:<digest> /bin/bash"처럼 쓴다.
var sudoDigestAlgorithms = []string{"sha224", "sha256", "sha384", "sha512"}

// sudoStripDigest는 명령 앞의 digest를 뗀다. digest는 실행 파일의 내용을 고정할 뿐이라 어떤 명령을 실행하는지는 그대로다.
func sudoStripDigest(spec string) string {
	for {
		algorithm, rest, found := strings.Cut(spec, ":")
		if !found || !slices.Contains(sudoDigestAlgorithms, algorithm) {
			return spec
		}
		_, spec = sudoCutField(rest)
	}
}

// sudoCutField는 첫 칸과 나머지를 나눈다. sudoers는 공백과 tab을 모두 칸 구분으로 쓴다.
func sudoCutField(text string) (string, string) {
	text = strings.TrimSpace(text)
	index := strings.IndexAny(text, " \t")
	if index < 0 {
		return text, ""
	}
	return text[:index], strings.TrimSpace(text[index:])
}

// sudoSplitSpecs는 명령 목록을 ','로 나눈다. Runas 칸 "(root, admin)" 안의 ','는 나누지 않는다.
// 괄호 밖의 '#'부터는 줄 끝 주석이라 읽지 않는다. Runas 칸의 "(#0)"은 uid다.
func sudoSplitSpecs(specs string) []string {
	var parts []string
	depth, start := 0, 0
	for index, char := range specs {
		switch char {
		case '#':
			if depth == 0 && (index == 0 || specs[index-1] != '\\') {
				return append(parts, specs[start:index])
			}
		case '(':
			depth++
		case ')':
			depth = max(depth-1, 0)
		case ',':
			if depth == 0 {
				parts = append(parts, specs[start:index])
				start = index + 1
			}
		}
	}
	return append(parts, specs[start:])
}

func sudoExpandCommand(item string, aliases map[string][]string, depth int) ([]string, bool) {
	if !sudoAliasName(item) {
		return []string{item}, true
	}
	members, found := aliases[item]
	if !found || depth >= sudoAliasMaxDepth {
		return nil, false
	}
	var commands []string
	for _, member := range members {
		if member == "ALL" || strings.HasPrefix(member, "!") {
			continue
		}
		expanded, ok := sudoExpandCommand(member, aliases, depth+1)
		if !ok {
			return nil, false
		}
		commands = append(commands, expanded...)
	}
	return commands, true
}

func sudoRunsAllWithoutPassword(rule string) bool {
	index := strings.LastIndex(rule, "NOPASSWD:")
	if index < 0 {
		return false
	}
	for _, command := range strings.Split(rule[index+len("NOPASSWD:"):], ",") {
		command = strings.TrimSpace(command)
		// NOPASSWD 뒤에 SETENV: 같은 태그가 더 올 수 있다.
		for {
			tag, rest, found := strings.Cut(command, ":")
			if !found || tag == "" || strings.ToUpper(tag) != tag || strings.ContainsAny(tag, " /") {
				break
			}
			// PASSWD: 뒤의 명령은 다시 비밀번호를 묻는다.
			if tag == "PASSWD" {
				return false
			}
			command = strings.TrimSpace(rest)
		}
		if command == "ALL" {
			return true
		}
	}
	return false
}

// firewallRule은 조건을 모두 판정한 규칙이다. 포트나 출발지처럼 일부 연결에만 맞는 규칙은 return만 넣는다.
type firewallRule struct {
	// verdict는 accept, drop, return, jump, goto, firewallMayReturn 중 하나다. target은 jump와 goto가 가리키는 chain이다.
	verdict, target string
	// family는 규칙이 맞는 주소 계열(ip, ip6)이다. 비어 있으면 두 계열에 모두 맞는다.
	family string
	// partial이면 새 TCP 연결에는 모두 맞지만 다른 트래픽에는 맞지 않을 수 있다.
	partial bool
}

// firewallMayReturn은 조건을 판정하지 못한 return이다.
const firewallMayReturn = "may return"

// firewallMaxJumps는 nftables가 허용하는 jump의 깊이다.
const firewallMaxJumps = 16

// firewallVerdict는 family의 주소로, 어떤 규칙도 따로 지정하지 않은 포트로 오는 새 TCP 연결이 chain에서 받는 판정이다. 비어 있으면 chain이
// 정하지 않았다는 뜻이다. 마지막 규칙만 보면 앞의 조건 없는 accept를 놓쳐 열린 host를 막혔다고 한다.
func firewallVerdict(chains map[string][]firewallRule, name, family string, depth int) string {
	if depth > firewallMaxJumps {
		return ""
	}
	mayReturn := false
	for _, rule := range chains[name] {
		if rule.family != "" && rule.family != family {
			continue
		}
		verdict := rule.verdict
		switch verdict {
		case firewallMayReturn:
			mayReturn = depth > 0
			continue
		case "return":
			return ""
		case "jump", "goto":
			verdict = firewallVerdict(chains, rule.target, family, depth+1)
			if verdict == "" {
				if rule.verdict == "goto" {
					return ""
				}
				continue
			}
		}
		// TCP만 버리는 규칙은 나머지 트래픽을 버린다는 근거가 아니다.
		if verdict == "drop" && rule.partial {
			continue
		}
		// ufw는 host로 오는 연결을 return으로 돌려보낸 뒤 나머지를 버린다. 이 drop을 믿으면 모두 허용한 host를 막혔다고 한다.
		if verdict == "drop" && mayReturn {
			return ""
		}
		return verdict
	}
	return ""
}

var (
	// nftStatement는 조건이 아닌 문장이다. counter와 log는 판정을 바꾸지 않는다.
	nftStatement = regexp.MustCompile(`^(?:counter(?: packets \d+ bytes \d+| name \S+)?|log(?: prefix "(?:\\.|[^"\\])*"| (?:level|group|snaplen|queue-threshold) \S+| flags (?:tcp \S+|ip options|skuid|ether|all))*|meta nftrace set [01]) `)
	nftAnyTCP    = regexp.MustCompile(`^(?:meta l4proto|(ip) protocol|(ip6) nexthdr) tcp `)
	nftFamily    = regexp.MustCompile(`^meta nfproto (?:(ipv4)|ipv6) `)
	nftAnyNew    = regexp.MustCompile(`^ct state (?:\{[^}]*\bnew\b[^}]*\}|(?:\w+,)*new(?:,\w+)*) `)
	nftVerdict   = regexp.MustCompile(`^(?:(accept|drop|return)|(reject)(?: with .+)?|(jump|goto) (\S+))$`)

	iptablesComment = regexp.MustCompile(`-m comment --comment (?:"(?:\\.|[^"\\])*"|\S+) `)
	iptablesAnyTCP  = regexp.MustCompile(`^-p tcp(?: -m tcp)? `)
	iptablesAnyNew  = regexp.MustCompile(`^-m (?:state --state|conntrack --ctstate) (?:\w+,)*NEW(?:,\w+)* `)
	iptablesVerdict = regexp.MustCompile(`^-([jg]) (\S+)(?: --reject-with \S+)?$`)
)

func parseNftRule(text string) (firewallRule, bool) {
	if index := strings.Index(text, " comment \""); index >= 0 {
		text = text[:index]
	}
	var rule firewallRule
	for {
		if length := len(nftStatement.FindString(text)); length > 0 {
			text = text[length:]
		} else if length := len(nftAnyNew.FindString(text)); length > 0 {
			text = text[length:]
		} else if match := nftAnyTCP.FindStringSubmatch(text); match != nil {
			text, rule.partial = text[len(match[0]):], true
			rule.family = cmp.Or(match[1]+match[2], rule.family)
		} else if match := nftFamily.FindStringSubmatch(text); match != nil {
			text, rule.family = text[len(match[0]):], "ip6"
			if match[1] != "" {
				rule.family = "ip"
			}
		} else {
			break
		}
	}
	match := nftVerdict.FindStringSubmatch(text)
	if match == nil && strings.HasSuffix(text, " return") {
		return firewallRule{verdict: firewallMayReturn}, true
	}
	if match == nil {
		return firewallRule{}, false
	}
	rule.verdict, rule.target = match[1]+match[3], match[4]
	if match[2] != "" {
		rule.verdict = "drop"
	}
	return rule, true
}

func parseIPTablesRule(text string) (firewallRule, bool) {
	text = iptablesComment.ReplaceAllString(text, "")
	var rule firewallRule
	for {
		if length := len(iptablesAnyNew.FindString(text)); length > 0 {
			text = text[length:]
		} else if length := len(iptablesAnyTCP.FindString(text)); length > 0 {
			text, rule.partial = text[length:], true
		} else {
			break
		}
	}
	match := iptablesVerdict.FindStringSubmatch(text)
	if match == nil && strings.HasSuffix(text, " -j RETURN") {
		return firewallRule{verdict: firewallMayReturn}, true
	}
	if match == nil {
		return firewallRule{}, false
	}
	switch match[2] {
	case "ACCEPT", "RETURN", "DROP":
		rule.verdict = strings.ToLower(match[2])
	case "REJECT":
		rule.verdict = "drop"
	default:
		rule.verdict, rule.target = "jump", match[2]
		if match[1] == "g" {
			rule.verdict = "goto"
		}
	}
	return rule, true
}

// parseNftInputChains는 `nft list ruleset`에서 input hook에 걸린 filter chain만 센다. iptables-nft가 만든 규칙도 여기에 보인다.
// arp, bridge, netdev 표는 host로 오는 IP 연결을 거르는 표가 아니라서 세지 않는다.
func parseNftInputChains(text string) auditFirewall {
	type inputChain struct {
		family, name string
		rules        int
		drops        bool
	}
	var inputs []*inputChain
	var input *inputChain
	chains := map[string][]firewallRule{}
	family, table, name := "", "", ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "table ") && strings.HasSuffix(line, "{"):
			if fields := strings.Fields(line); len(fields) >= 3 {
				family, table = fields[1], fields[1]+" "+fields[2]+" "
			}
		case strings.HasPrefix(line, "chain ") && strings.HasSuffix(line, "{"):
			name, input = table+strings.Fields(line)[1], nil
		case name != "" && line == "}":
			name = ""
		case name != "" && strings.HasPrefix(line, "type filter hook input"):
			_, policy, _ := strings.Cut(line, "policy ")
			input = &inputChain{family: family, name: name, drops: strings.TrimSuffix(strings.TrimSpace(policy), ";") == "drop"}
			if family == "ip" || family == "ip6" || family == "inet" {
				inputs = append(inputs, input)
			}
		case name != "" && line != "" && !strings.HasPrefix(line, "#"):
			if input != nil {
				input.rules++
			}
			if rule, ok := parseNftRule(line); ok {
				if rule.target != "" {
					rule.target = table + rule.target
				}
				chains[name] = append(chains[name], rule)
			}
		}
	}
	firewall := auditFirewall{Tool: "nftables", V6Known: true}
	for _, input := range inputs {
		drops := func(family string) bool {
			verdict := firewallVerdict(chains, input.name, family, 0)
			return verdict == "drop" || verdict == "" && input.drops
		}
		firewall.Chains++
		firewall.Rules += input.rules
		// inet 표는 IPv4와 IPv6를 함께 거른다. ip 표는 IPv4만, ip6 표는 IPv6만 거른다. 같은 계열의 chain은 하나라도 버리면 막힌다.
		if input.family != "ip6" {
			firewall.Drops = firewall.Drops || drops("ip")
		}
		if input.family != "ip" {
			firewall.V6Chains++
			firewall.V6Rules += input.rules
			firewall.V6Drops = firewall.V6Drops || drops("ip6")
		}
	}
	return firewall
}

// parseIPTablesInput은 `iptables-save`의 filter 표에서 INPUT chain을 읽는다. legacy iptables의 규칙은 nft에 보이지 않는다.
func parseIPTablesInput(text string) auditFirewall {
	firewall := auditFirewall{Tool: "iptables"}
	chains := map[string][]firewallRule{}
	table := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "*"):
			table = line[1:]
		case table != "filter":
		case strings.HasPrefix(line, ":INPUT "):
			firewall.Chains++
			fields := strings.Fields(line)
			firewall.Drops = len(fields) > 1 && fields[1] == "DROP"
		case strings.HasPrefix(line, "-A "):
			chain, rest, _ := strings.Cut(line[len("-A "):], " ")
			if chain == "INPUT" {
				firewall.Rules++
			}
			if rule, ok := parseIPTablesRule(rest); ok {
				chains[chain] = append(chains[chain], rule)
			}
		}
	}
	if verdict := firewallVerdict(chains, "INPUT", "", 0); verdict != "" {
		firewall.Drops = verdict == "drop"
	}
	return firewall
}

// compareKernelReleases는 숫자 부분을 숫자로 비교한다. 문자열로 비교하면 6.8.0-9가 6.8.0-10보다 새것이 된다.
func compareKernelReleases(a, b string) int {
	split := func(value string) []string {
		var parts []string
		start := 0
		for index := 1; index <= len(value); index++ {
			if index == len(value) || isDigit(value[index]) != isDigit(value[start]) {
				parts = append(parts, value[start:index])
				start = index
			}
		}
		return parts
	}
	left, right := split(a), split(b)
	for index := 0; index < len(left) && index < len(right); index++ {
		x, xErr := strconv.Atoi(left[index])
		y, yErr := strconv.Atoi(right[index])
		if xErr == nil && yErr == nil {
			if x != y {
				return x - y
			}
			continue
		}
		if comparison := strings.Compare(left[index], right[index]); comparison != 0 {
			return comparison
		}
	}
	return len(left) - len(right)
}

func isDigit(value byte) bool { return value >= '0' && value <= '9' }

func auditResult(id string, status Status, summary string) Result {
	return Result{Probe: "audit." + id, Status: status, StartedAt: time.Now().UTC(), Summary: summary}
}

// auditSkip은 원천을 읽지 못한 항목이다. 권한 때문이면 root가 필요하다고 알린다.
func auditSkip(id, source string, err error) Result {
	if errors.Is(err, errAuditNeedsRoot) || errors.Is(err, fs.ErrPermission) {
		return auditResult(id, StatusSkip, T("audit.skip.needs_root", source))
	}
	return auditResult(id, StatusSkip, T("audit.skip.unreadable", source, infoSingleLine(err.Error())))
}

func evaluateAudit(facts auditFacts) []Result {
	results := []Result{
		auditExposure(facts),
		auditFirewallResult(facts),
		auditIPv6Open(facts),
		auditIPForward(facts),
		auditReverseTunnel(facts),
		auditSSHRootLogin(facts),
		auditSSHPassword(facts),
		auditSSHForwarding(facts),
		auditAuthorizedKeys(facts),
		auditKeyChanged(facts),
		auditExtraSSHDResult(facts),
		auditUID0(facts),
		auditEmptyPasswords(facts),
		auditSudo(facts),
		auditSudoEscape(facts),
		auditRootGroups(facts),
		auditLoginMismatch(facts),
		auditLoginLocalSource(facts),
		auditHistoryTampered(facts),
		auditHistoryDisabled(facts),
		auditProcessExe(facts),
		auditProcessPreload(facts),
		auditSocketShellResult(facts),
		auditRawSocketResult(facts),
		auditRemoteShareResult(facts),
		auditPersistChanged(facts),
		auditSensitiveModes(facts),
		auditPath(facts),
		auditFileRootExec(facts),
		auditPkgModified(facts),
		auditFileSUID(facts),
		auditKernelSysctl(facts),
		auditKernelTaint(facts),
		auditKernelLSM(facts),
		auditContainerEscape(facts),
		auditContainerdEscape(facts),
	}
	if facts.Container != "" {
		results = append(results, auditPrivileged(facts), auditDockerSocket(facts), auditRootUser(facts), auditHostNamespace(facts))
	}
	if facts.Mac != nil {
		results = append(results, auditMacSIP(*facts.Mac), auditMacGatekeeper(*facts.Mac))
	}
	return results
}

type auditExposed struct {
	labels, evidence []string
	ports            []int
	published        bool
}

func (exposed *auditExposed) add(name string, socket listenSocket) {
	label := fmt.Sprintf("%s/%d", name, socket.Port)
	if !slices.Contains(exposed.labels, label) {
		exposed.labels = append(exposed.labels, label)
		exposed.ports = append(exposed.ports, socket.Port)
	}
	exposed.published = exposed.published || socket.Process == "docker-proxy"
	line := fmt.Sprintf("%s %s:%d", socket.Proto, socket.Address, socket.Port)
	if socket.Process != "" {
		line += "  " + socket.Process
	}
	exposed.evidence = append(exposed.evidence, line)
}

func auditExposure(facts auditFacts) Result {
	const id = "net.exposed"
	if facts.ListenErr != nil {
		return auditSkip(id, "sockets", facts.ListenErr)
	}
	var rest, allowed auditExposed
	seen := map[string]bool{}
	for _, socket := range facts.Listen {
		name, sensitive := auditSensitivePorts[socket.Port]
		scope := listenBindingScope(socket.Proto, socket.Address)
		if !sensitive || (scope != "all" && scope != "specific") {
			continue
		}
		key := fmt.Sprintf("%s %s %d", socket.Proto, socket.Address, socket.Port)
		if seen[key] {
			continue
		}
		seen[key] = true
		if slices.Contains(facts.AllowPorts, socket.Port) {
			allowed.add(name, socket)
		} else {
			rest.add(name, socket)
		}
	}
	var result Result
	switch {
	case len(rest.labels) == 0 && len(allowed.labels) == 0 && facts.ListenPartial:
		result = auditResult(id, StatusSkip, T("audit.net.listen_partial"))
	case len(rest.labels) == 0 && len(allowed.labels) == 0:
		result = auditResult(id, StatusPass, T("audit.net.exposed_none", len(facts.Listen)))
	case len(rest.labels) == 0:
		// 모두 허용한 포트여도 판정을 지우지 않는다. 원래 판정을 accepted로 보인다.
		result = acceptAuditResult(auditExposureResult(facts, allowed))
		result.Metrics["allowed_ports"] = allowed.ports
		result.Warnings = append(result.Warnings, T("audit.net.allowed_ports", strings.Join(allowed.labels, ", ")))
	default:
		result = auditExposureResult(facts, rest)
		if len(allowed.labels) > 0 {
			result.Metrics = map[string]interface{}{"allowed_ports": allowed.ports}
			result.Warnings = append(result.Warnings, T("audit.net.allowed_ports", strings.Join(allowed.labels, ", ")))
		}
	}
	if facts.ListenPartial && result.Status != StatusSkip {
		result.Warnings = append(result.Warnings, T("audit.net.listen_partial"))
	}
	if published := auditDockerPublished(facts); published != "" {
		if result.Status == StatusPass {
			result = auditResult(id, StatusWarn, published)
			result.Next = "docker ps --format '{{.Names}}  {{.Ports}}'"
		} else {
			result.Warnings = append(result.Warnings, published)
		}
	}
	return result
}

func auditExposureResult(facts auditFacts, exposed auditExposed) Result {
	const id = "net.exposed"
	ports := strings.Join(exposed.labels, ", ")
	var result Result
	switch {
	case facts.FirewallErr != nil:
		result = auditResult(id, StatusWarn, T("audit.net.exposed_unknown", ports))
	case facts.Firewall.Drops:
		result = auditResult(id, StatusWarn, T("audit.net.exposed_filtered", ports))
	case facts.Firewall.perApp():
		result = auditResult(id, StatusWarn, T("audit.net.exposed_app_filter", ports))
	case facts.Firewall.PFUnknown:
		result = auditResult(id, StatusWarn, T("audit.net.exposed_pf_unknown", ports))
	default:
		result = auditResult(id, StatusFail, T("audit.net.exposed_open", ports))
		result.Error = &DiagnosticError{Kind: "exposure", Message: result.Summary}
	}
	result.Evidence = []Evidence{{Label: T("audit.evidence.sockets"), Value: strings.Join(exposed.evidence, "\n")}}
	result.Warnings = []string{T("audit.net.cloud_note")}
	// docker가 publish한 포트는 nat 표에서 DNAT되어 INPUT이 아니라 FORWARD를 지난다. INPUT의 drop 정책은 막지 못한다.
	if exposed.published {
		result.Warnings = append(result.Warnings, T("audit.net.docker_note"))
	}
	result.Next = "edc listen -v"
	return result
}

func auditFirewallResult(facts auditFacts) Result {
	const id = "net.firewall"
	if errors.Is(facts.FirewallErr, errAuditNoFirewallTool) {
		return auditResult(id, StatusSkip, T("audit.skip.no_firewall_tool"))
	}
	if facts.FirewallErr != nil {
		return auditSkip(id, cmp.Or(facts.FirewallSource, "nft/iptables-save"), facts.FirewallErr)
	}
	if facts.Firewall.ALF {
		return auditDarwinFirewallResult(facts)
	}
	firewall := facts.Firewall
	if firewall.Drops {
		return auditResult(id, StatusPass, T("audit.net.firewall_drops", firewall.Tool, firewall.Chains, firewall.Rules))
	}
	if firewall.Rules > 0 {
		// 규칙이 있으면 특정 포트를 막고 있을 수 있다. 순서와 조건까지 해석하지 않으므로 경고하지 않는다.
		return auditResult(id, StatusPass, T("audit.net.firewall_rules", firewall.Tool, firewall.Rules))
	}
	result := auditResult(id, StatusWarn, T("audit.net.firewall_open", firewall.Tool))
	result.Warnings = []string{T("audit.net.cloud_note")}
	result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: fmt.Sprintf("%s  input chain %d  rule %d  drop %t", firewall.Tool, firewall.Chains, firewall.Rules, firewall.Drops)}}
	result.Next = "sudo nft list ruleset"
	if firewall.Tool == "iptables" {
		result.Next = "sudo iptables-save -t filter"
	}
	return result
}

// auditSysctlSourceNext는 sysctl 값을 정한 설정 파일을 찾는 명령이다. 줄이 나오지 않으면 그 값은 커널 기본값이거나 실행 중에 바뀐 값이다.
// grep은 없는 경로를 받으면 -s를 주어도 줄을 찾고서 종료 상태 2로 끝난다. 그래서 이 호스트에 있는 경로만 넘기고, 하나도 없으면 명령을 적지 않는다.
func auditSysctlSourceNext(name string, paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	return "grep -rnsF " + quoteLocalShellWord(name) + " " + strings.Join(paths, " ")
}

func auditIPForward(facts auditFacts) Result {
	const id = "net.ip_forward"
	name := cmp.Or(facts.IPForwardName, "net.ipv4.ip_forward")
	if facts.IPForwardErr != nil {
		return auditSkip(id, name, facts.IPForwardErr)
	}
	// macOS는 sysctl.d가 없어 값을 정한 파일을 찾는 명령을 적지 않는다.
	next := ""
	if strings.HasPrefix(name, "net.ipv4.") {
		next = auditSysctlSourceNext(name, facts.SysctlSources)
	}
	switch {
	case facts.IPForward == "0":
		return auditResult(id, StatusPass, T("audit.net.forward_off"))
	case facts.ContainerHost != "":
		return auditResult(id, StatusPass, T("audit.net.forward_container", facts.ContainerHost))
	case facts.VMContainers:
		result := auditResult(id, StatusWarn, T("audit.net.forward_on_host"))
		result.Next = next
		result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: facts.IPForwardName + " = " + facts.IPForward}}
		return result
	default:
		markers := make([]string, 0, len(auditContainerMarkers))
		for _, marker := range auditContainerMarkers {
			markers = append(markers, marker.path)
		}
		result := auditResult(id, StatusWarn, T("audit.net.forward_on"))
		result.Next = next
		result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: name + " = " + facts.IPForward + "\n" + T("audit.net.forward_markers", strings.Join(markers, ", "))}}
		return result
	}
}

func auditSSHConfigSkip(id string, facts auditFacts) (Result, bool) {
	if errors.Is(facts.SSHDErr, fs.ErrNotExist) {
		return auditResult(id, StatusSkip, T("audit.skip.no_sshd", facts.SSHDPath)), true
	}
	if facts.SSHDErr != nil {
		return auditSkip(id, facts.SSHDPath, facts.SSHDErr), true
	}
	return Result{}, false
}

func auditSSHMatchWarning(result Result, facts auditFacts) Result {
	if facts.SSHD.Match {
		result.Warnings = append(result.Warnings, T("audit.ssh.match_note"))
	}
	return result
}

func auditSSHRootLogin(facts auditFacts) Result {
	const id = "ssh.root_login"
	if result, skip := auditSSHConfigSkip(id, facts); skip {
		return result
	}
	// OpenSSH 7.0부터 기본값은 prohibit-password다. root는 key로만 들어온다.
	value, source := facts.SSHD.value("permitrootlogin", "prohibit-password")
	advice := ""
	if value == "yes" {
		advice = T("audit.ssh.advice_root")
	}
	evidence := auditSSHDEvidence(facts.SSHD, sshdDefault{"permitrootlogin", "prohibit-password", advice})
	if value == "yes" {
		result := auditResult(id, StatusWarn, T("audit.ssh.root_login_yes", source))
		result.Next = auditSSHDNext
		result.Evidence = []Evidence{evidence}
		return auditSSHMatchWarning(result, facts)
	}
	result := auditResult(id, StatusPass, T("audit.ssh.root_login_ok", value, source))
	result.Evidence = []Evidence{evidence}
	return auditSSHMatchWarning(result, facts)
}

const auditSSHDNext = "sudo sshd -T | grep -Ei '^(permitrootlogin|passwordauthentication|kbdinteractiveauthentication|permitemptypasswords|usepam) '"

func auditSSHPassword(facts auditFacts) Result {
	const id = "ssh.password_auth"
	if result, skip := auditSSHConfigSkip(id, facts); skip {
		return result
	}
	password, passwordSource := facts.SSHD.value("passwordauthentication", "yes")
	keyboard, keyboardSource := facts.SSHD.value("kbdinteractiveauthentication", "yes")
	pam, pamSource := facts.SSHD.value("usepam", "no")
	empty, _ := facts.SSHD.value("permitemptypasswords", "no")
	var methods []string
	if password == "yes" {
		methods = append(methods, "PasswordAuthentication ("+passwordSource+")")
	}
	// keyboard-interactive는 PAM을 거칠 때 비밀번호를 묻는다. PAM이 꺼져 있으면 비밀번호 방식이 아니다.
	if keyboard == "yes" && pam == "yes" {
		methods = append(methods, "KbdInteractiveAuthentication ("+keyboardSource+") + UsePAM ("+pamSource+")")
	}
	settings := []sshdDefault{{"passwordauthentication", "yes", ""}, {"kbdinteractiveauthentication", "yes", ""}, {"usepam", "no", ""}, {"permitemptypasswords", "no", ""}}
	if password == "yes" {
		settings[0].advice = T("audit.ssh.advice_password")
	}
	if keyboard == "yes" && pam == "yes" {
		settings[1].advice = T("audit.ssh.advice_kbd")
	}
	if empty == "yes" {
		settings[3].advice = T("audit.ssh.advice_empty")
	}
	evidence := auditSSHDEvidence(facts.SSHD, settings...)
	var result Result
	switch {
	case len(methods) == 0:
		result = auditResult(id, StatusPass, T("audit.ssh.password_off"))
		result.Evidence = []Evidence{evidence}
		return auditSSHMatchWarning(result, facts)
	case empty == "yes":
		result = auditResult(id, StatusFail, T("audit.ssh.empty_passwords"))
		result.Error = &DiagnosticError{Kind: "ssh", Message: result.Summary}
	default:
		result = auditResult(id, StatusWarn, T("audit.ssh.password_on", strings.Join(methods, ", ")))
	}
	result.Evidence = []Evidence{evidence}
	result.Next = auditSSHDNext
	return auditSSHMatchWarning(result, facts)
}

func auditAuthorizedKeys(facts auditFacts) Result {
	const id = "ssh.key_files"
	if facts.PasswdErr != nil {
		return auditSkip(id, facts.passwdSource(), facts.PasswdErr)
	}
	var bad []string
	firstBad := ""
	keys := 0
	for _, file := range facts.KeyFiles {
		if file.Keys {
			keys++
		}
		var problems []string
		if file.Mode != 0 {
			problems = append(problems, fmt.Sprintf("mode %s", file.Mode))
		}
		if file.BadOwner {
			problems = append(problems, T("audit.evidence.other_owner"))
		}
		if len(problems) > 0 {
			if len(bad) == 0 {
				firstBad = file.Path
			}
			bad = append(bad, file.Path+"  "+strings.Join(problems, ", "))
		}
	}
	var result Result
	if len(bad) == 0 {
		result = auditResult(id, StatusPass, T("audit.ssh.keys_ok", keys))
	} else {
		result = auditResult(id, StatusFail, T("audit.ssh.keys_bad", len(bad)))
		result.Error = &DiagnosticError{Kind: "permission", Message: result.Summary}
		result.Next = "ls -ld " + quoteLocalShellWord(firstBad)
		result.Evidence = []Evidence{{Label: T("audit.evidence.files"), Value: strings.Join(bad, "\n")}}
	}
	if facts.KeySkipped > 0 {
		result.Warnings = []string{T("audit.ssh.keys_skipped", facts.KeySkipped)}
	}
	return result
}

// auditAccountLines는 계정마다 uid, gid, 홈, shell을 적는다. shell이 nologin이면 그 계정으로 로그인할 수 없어 위험이 다르다.
func auditAccountLines(passwd []auditPasswd, names []string) string {
	lines := make([]string, 0, len(names))
	for _, name := range names {
		line := name
		if index := slices.IndexFunc(passwd, func(entry auditPasswd) bool { return entry.Name == name }); index >= 0 {
			entry := passwd[index]
			line = fmt.Sprintf("%s  uid %d  gid %d  %s  %s", entry.Name, entry.UID, entry.GID, entry.Home, entry.Shell)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func auditUID0(facts auditFacts) Result {
	const id = "user.uid0"
	if facts.PasswdErr != nil {
		return auditSkip(id, facts.passwdSource(), facts.PasswdErr)
	}
	var others []string
	for _, entry := range facts.Passwd {
		if entry.UID == 0 && entry.Name != "root" {
			others = append(others, entry.Name)
		}
	}
	if len(others) == 0 {
		return auditResult(id, StatusPass, T("audit.account.uid0_ok"))
	}
	result := auditResult(id, StatusFail, T("audit.account.uid0_bad", strings.Join(others, ", ")))
	result.Error = &DiagnosticError{Kind: "account", Message: result.Summary}
	result.Next = "id " + quoteLocalShellWord(others[0])
	result.Evidence = []Evidence{{Label: T("audit.evidence.accounts"), Value: auditAccountLines(facts.Passwd, others)}}
	return result
}

func auditEmptyPasswords(facts auditFacts) Result {
	const id = "user.empty_pass"
	if facts.ShadowErr != nil {
		return auditSkip(id, "/etc/shadow", facts.ShadowErr)
	}
	if len(facts.EmptyPass) == 0 {
		return auditResult(id, StatusPass, T("audit.account.empty_ok"))
	}
	result := auditResult(id, StatusFail, T("audit.account.empty_bad", strings.Join(facts.EmptyPass, ", ")))
	result.Error = &DiagnosticError{Kind: "account", Message: result.Summary}
	result.Next = "sudo passwd -l " + facts.EmptyPass[0]
	result.Evidence = []Evidence{{Label: T("audit.evidence.accounts"), Value: auditAccountLines(facts.Passwd, facts.EmptyPass)}}
	return result
}

func auditSudo(facts auditFacts) Result {
	const id = "user.sudo_nopass"
	if facts.SudoErr != nil {
		return auditSkip(id, "/etc/sudoers", facts.SudoErr)
	}
	if len(facts.Sudo) == 0 {
		return auditResult(id, StatusPass, T("audit.account.sudo_ok"))
	}
	result := auditResult(id, StatusWarn, T("audit.account.sudo_bad", len(facts.Sudo)))
	// 규칙 줄은 readSudoersFile이 "<파일>: <규칙>"으로 적는다. 근거에 없는 줄 번호를 그 파일에서 찾는다.
	if file, _, found := strings.Cut(facts.Sudo[0], ": "); found {
		result.Next = "sudo grep -n NOPASSWD " + quoteLocalShellWord(file)
	}
	result.Evidence = []Evidence{{Label: T("audit.evidence.rules"), Value: strings.Join(facts.Sudo, "\n")}}
	return result
}

func auditRootGroups(facts auditFacts) Result {
	const id = "user.root_groups"
	if facts.GroupErr != nil {
		return auditSkip(id, "/etc/group", facts.GroupErr)
	}
	if len(facts.RootGroups) == 0 {
		return auditResult(id, StatusPass, T("audit.account.groups_ok"))
	}
	var parts, lines []string
	next := ""
	for _, group := range []string{"docker", "lxd"} {
		if members := facts.RootGroups[group]; len(members) > 0 {
			if next == "" {
				next = "id " + quoteLocalShellWord(members[0])
			}
			parts = append(parts, group+": "+strings.Join(members, ", "))
			for _, line := range strings.Split(auditAccountLines(facts.Passwd, members), "\n") {
				lines = append(lines, group+"  "+line)
			}
		}
	}
	result := auditResult(id, StatusWarn, T("audit.account.groups_bad", strings.Join(parts, " · ")))
	result.Next = next
	result.Evidence = []Evidence{{Label: T("audit.evidence.accounts"), Value: strings.Join(lines, "\n")}}
	return result
}

func auditSensitiveModes(facts auditFacts) Result {
	const id = "file.sensitive"
	var bad []string
	next := ""
	for _, file := range facts.Sensitive {
		if file.Mode != 0 {
			if len(bad) == 0 {
				next = "ls -l " + quoteLocalShellWord(file.Path)
			}
			bad = append(bad, fmt.Sprintf("%s  %s", file.Path, auditModeWords(file.Mode)))
		}
	}
	if len(bad) == 0 {
		return auditResult(id, StatusPass, T("audit.file.sensitive_ok", len(facts.Sensitive)))
	}
	result := auditResult(id, StatusFail, T("audit.file.sensitive_bad", len(bad)))
	result.Error = &DiagnosticError{Kind: "permission", Message: result.Summary}
	result.Next = next
	result.Evidence = []Evidence{{Label: T("audit.evidence.files"), Value: strings.Join(bad, "\n")}}
	return result
}

func auditModeWords(bits fs.FileMode) string {
	var words []string
	if bits&0o004 != 0 {
		words = append(words, T("audit.evidence.other_read"))
	}
	if bits&0o002 != 0 {
		words = append(words, T("audit.evidence.other_write"))
	}
	return strings.Join(words, ", ")
}

func auditPath(facts auditFacts) Result {
	const id = "file.path_writable"
	if len(facts.PathBad) == 0 {
		return auditResult(id, StatusPass, T("audit.file.path_ok", len(facts.PathDirs)))
	}
	result := auditResult(id, StatusFail, T("audit.file.path_bad", strings.Join(facts.PathBad, ", ")))
	result.Error = &DiagnosticError{Kind: "permission", Message: result.Summary}
	// 누구나 쓸 수 있는 디렉터리에 무엇이 들어 있는지 본다. 상대 경로 항목은 열 디렉터리가 없다.
	if index := slices.IndexFunc(facts.PathBad, filepath.IsAbs); index >= 0 {
		result.Next = "ls -la " + quoteLocalShellWord(facts.PathBad[index])
	}
	if len(facts.PathDetails) > 0 {
		result.Evidence = []Evidence{{Label: T("audit.evidence.paths"), Value: strings.Join(facts.PathDetails, "\n")}}
	}
	return result
}

func auditKernelSysctl(facts auditFacts) Result {
	const id = "kernel.sysctl"
	var bad, all []string
	next := ""
	for _, rule := range auditSysctlRules {
		value, ok := facts.Sysctl[rule.name]
		if !ok {
			continue
		}
		line := fmt.Sprintf("%s = %s", rule.name, value)
		number, err := strconv.Atoi(value)
		if err != nil || !rule.ok(number) {
			if len(bad) == 0 {
				next = auditSysctlSourceNext(rule.name, facts.SysctlSources)
			}
			bad = append(bad, fmt.Sprintf("%s=%s (want %s)", rule.name, value, rule.want))
			line += "  (want " + rule.want + ")"
		}
		all = append(all, line)
	}
	if len(all) == 0 {
		return auditResult(id, StatusSkip, T("audit.skip.no_sysctl"))
	}
	var result Result
	if len(bad) == 0 {
		result = auditResult(id, StatusPass, T("audit.kernel.sysctl_ok", len(all)))
	} else {
		result = auditResult(id, StatusWarn, T("audit.kernel.sysctl_bad", strings.Join(bad, ", ")))
		result.Next = next
	}
	result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: strings.Join(all, "\n")}}
	return result
}

// readAuditBootTime은 /proc/stat의 btime이다. 읽지 못하면 0이다.
func readAuditBootTime(path string) time.Time {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			if seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
				return time.Unix(seconds, 0)
			}
		}
	}
	return time.Time{}
}

func auditPrivileged(facts auditFacts) Result {
	const id = "ctr.privileged"
	if facts.CapErr != nil {
		return auditSkip(id, facts.CapSource, facts.CapErr)
	}
	capEff := fmt.Sprintf("0x%016x", facts.CapEff)
	mask := uint64(1)<<(facts.CapLast+1) - 1
	if facts.CapEff&mask != mask {
		return auditResult(id, StatusPass, T("audit.ctr.caps_limited", capEff))
	}
	result := auditResult(id, StatusFail, T("audit.ctr.privileged", facts.Container, capEff))
	result.Error = &DiagnosticError{Kind: "container", Message: result.Summary}
	result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: fmt.Sprintf("CapEff = %s  (%s)\ncap_last_cap = %d", capEff, facts.CapSource, facts.CapLast)}}
	return result
}

func auditDockerSocket(facts auditFacts) Result {
	const id = "ctr.docker_sock"
	if facts.DockerSock != "" {
		result := auditResult(id, StatusFail, T("audit.ctr.sock_mounted", facts.DockerSock))
		result.Error = &DiagnosticError{Kind: "container", Message: result.Summary}
		result.Evidence = []Evidence{{Label: T("audit.evidence.files"), Value: facts.DockerSock + "  socket"}}
		return result
	}
	if facts.DockerSockErr != nil {
		return auditSkip(id, facts.DockerSockAt, facts.DockerSockErr)
	}
	return auditResult(id, StatusPass, T("audit.ctr.sock_none"))
}

func auditRootUser(facts auditFacts) Result {
	const id = "ctr.root_user"
	if facts.EUID == 0 {
		result := auditResult(id, StatusWarn, T("audit.ctr.root_user", facts.Container))
		result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: fmt.Sprintf("euid = %d\ncontainer = %s", facts.EUID, facts.Container)}}
		return result
	}
	return auditResult(id, StatusPass, T("audit.ctr.user_ok", facts.EUID))
}

func auditHostNamespace(facts auditFacts) Result {
	const id = "ctr.host_ns"
	if facts.PIDNSErr != nil {
		return auditSkip(id, "/proc/self/ns/pid", facts.PIDNSErr)
	}
	if facts.PIDNS != auditHostPIDNamespace {
		return auditResult(id, StatusPass, T("audit.ctr.own_pid", facts.PIDNS))
	}
	summary := T("audit.ctr.host_pid")
	if facts.NetErr == nil && facts.HostNet {
		summary = T("audit.ctr.host_pid_net")
	}
	result := auditResult(id, StatusFail, summary)
	result.Error = &DiagnosticError{Kind: "container", Message: result.Summary}
	values := "pid namespace = " + facts.PIDNS
	if facts.NetErr == nil {
		values += fmt.Sprintf("\nnet namespace = PID 1: %t", facts.HostNet)
	}
	result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: values}}
	if facts.NetErr != nil {
		result.Warnings = []string{T("audit.ctr.net_unknown", facts.NetSource, infoSingleLine(facts.NetErr.Error()))}
	}
	return result
}
