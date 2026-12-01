package edc

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseDsclUsers(t *testing.T) {
	// 실제 dscl -readall 출력의 모양이다. 공백이 든 RecordName과 홈 두 개를 함께 쓴다.
	text := "NFSHomeDirectory: /var/root /private/var/root\nPrimaryGroupID: 0\nRecordName:\n root\n BUILTIN\\Local System\nUniqueID: 0\nUserShell: /bin/sh\n-\n" +
		"NFSHomeDirectory: /var/virusmails\nPrimaryGroupID: 83\nRecordName: _amavisd amavisd\nUniqueID: 83\nUserShell: /usr/bin/false\n-\n" +
		"NFSHomeDirectory: /Users/dev\nPrimaryGroupID: 20\nRecordName: dev\nUniqueID: 501\nUserShell: /bin/zsh\n-\n" +
		"RecordName: broken\nUserShell: /bin/zsh\n"
	got := parseDsclUsers(text)
	want := []auditPasswd{
		{Name: "root", UID: 0, GID: 0, Home: "/var/root", Shell: "/bin/sh"},
		{Name: "_amavisd", UID: 83, GID: 83, Home: "/var/virusmails", Shell: "/usr/bin/false"},
		{Name: "dev", UID: 501, GID: 20, Home: "/Users/dev", Shell: "/bin/zsh"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestParseDsclSearchPath(t *testing.T) {
	if got := parseDsclSearchPath("CSPSearchPath: /Local/Default\n"); got != "" {
		t.Fatalf("로컬 노드만 있는데 %q", got)
	}
	if got := parseDsclSearchPath("CSPSearchPath:\n /Local/Default\n /Active Directory/CORP/All Domains\n"); got != "/Active Directory/CORP/All Domains" {
		t.Fatalf("got %q", got)
	}
}

func TestDarwinAccountsUseLoginUID(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/Users/dev/.ssh/authorized_keys", "ssh-ed25519 AAAA\n", 0o600)
	writeAuditFile(t, root, "/var/db/svc/.ssh/authorized_keys", "ssh-ed25519 AAAA\n", 0o600)
	accounts := []auditPasswd{{Name: "dev", UID: 501, Home: "/Users/dev"}, {Name: "_svc", UID: 300, Home: "/var/db/svc"}}
	sources := auditSources{root: root, owner: func(fs.FileInfo) (uint32, bool) { return 501, true },
		accounts: auditAccountSource{read: func() ([]auditPasswd, error) { return accounts, nil }, loginUID: darwinLoginUID}}
	files, _ := collectAuditKeyFiles(sources, accounts, auditKeyFilePatterns(sshdConfig{}))
	var paths []string
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	if !reflect.DeepEqual(paths, []string{"/Users/dev/.ssh", "/Users/dev/.ssh/authorized_keys"}) {
		t.Fatalf("UID 501 계정만 보아야 한다: %q", paths)
	}
	// 기본 계정 원천은 Linux 기준이라 UID 501을 서비스 계정으로 본다.
	if (auditSources{root: root}).loginAccount(accounts[0]) {
		t.Fatal("Linux 기준에서 UID 501을 로그인 계정으로 보았다")
	}
}

func TestParseSocketFilterState(t *testing.T) {
	for text, want := range map[string]int{
		"Firewall is disabled. (State = 0)\n":                                               darwinALFOff,
		"Firewall is enabled. (State = 1)\n":                                                darwinALFApps,
		"Firewall is blocking all non-essential traffic. (State = 2)":                       darwinALFBlockAll,
		"Firewall is enabled. (State = 1)\nFirewall has block all state set to enabled.\n":  darwinALFBlockAll,
		"Firewall is enabled. (State = 1)\nFirewall has block all state set to disabled.\n": darwinALFApps,
		"Firewall is disabled. (State = 0)\nFirewall has block all state set to enabled.\n": darwinALFOff,
	} {
		got, err := parseSocketFilterState(text)
		if err != nil || got != want {
			t.Errorf("%q = %d, %v", text, got, err)
		}
	}
	for _, text := range []string{"", "Firewall is enabled.", "(State = 7)"} {
		if _, err := parseSocketFilterState(text); err == nil {
			t.Errorf("%q를 읽었다", text)
		}
	}
}

func TestParsePFStatus(t *testing.T) {
	enabled, err := parsePFStatus("No ALTQ support in kernel\nStatus: Enabled for 0 days 00:01:02           Debug: Urgent\n")
	if err != nil || !enabled {
		t.Fatalf("enabled = %t, %v", enabled, err)
	}
	if enabled, err := parsePFStatus("Status: Disabled                              Debug: Urgent\n"); err != nil || enabled {
		t.Fatalf("disabled = %t, %v", enabled, err)
	}
	if _, err := parsePFStatus("pfctl: /dev/pf: Permission denied\n"); err == nil {
		t.Fatal("Status 줄이 없는데 읽었다")
	}
}

func TestParsePFInputRules(t *testing.T) {
	tests := []struct {
		name string
		text string
		want pfInputRules
	}{
		{"macOS default", "scrub-anchor \"com.apple/*\" all fragment reassemble\nanchor \"com.apple/*\" all\n", pfInputRules{}},
		{"block then allow ssh", "block drop in all\npass in proto tcp from any to any port = 22 flags S/SA keep state\npass out all flags S/SA keep state\n",
			pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, V4Drops: true, V6Drops: true, CatchAll: 1}},
		{"later pass all wins", "block drop in all\npass in all flags S/SA keep state\n", pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, CatchAll: 2}},
		{"quick pass stops", "pass in quick all\nblock drop in all\n", pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, CatchAll: 2}},
		{"quick block stops", "block drop in quick all\npass in all\n", pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, V4Drops: true, V6Drops: true, CatchAll: 2}},
		{"inet only", "block return in inet all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V4Drops: true, CatchAll: 1}},
		{"interface only", "block drop in on en0 all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1}},
		{"out ignored", "block drop out all\n", pfInputRules{}},
		// 모르는 조건이 붙은 pass는 모두 통과시킨다고 본다. 앞의 block을 실제보다 넓게 보지 않는다.
		{"unknown pass condition", "block drop in all\npass in all tagged trusted flags S/SA keep state\n", pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, CatchAll: 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parsePFInputRules(tt.text); got != tt.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// pfctl -nvf가 macOS 27.0.1에서 찍은 정규형이다. pfctl -s rules와 같은 형식으로 규칙을 출력하고 root 없이 실행된다.
func TestParsePFInputRulesCapturedOutput(t *testing.T) {
	tests := []struct {
		text string
		want pfInputRules
	}{
		{"block drop in all\npass in proto tcp from any to any port = 22 flags S/SA keep state\npass in quick on lo0 all flags S/SA keep state\nblock return in inet6 all\npass out all flags S/SA keep state\n",
			pfInputRules{Rules: 4, Blocks: 2, V4: 3, V6: 4, V4Drops: true, V6Drops: true, CatchAll: 2}},
		{"block drop in log all\npass in all flags S/SA keep state\n", pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, CatchAll: 2}},
		{"pass in quick all flags S/SA keep state\nblock drop in all\n", pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, CatchAll: 2}},
		{"block drop in log quick inet all\npass in inet6 all flags S/SA keep state\n", pfInputRules{Rules: 2, Blocks: 1, V4: 1, V6: 1, V4Drops: true, CatchAll: 2}},
		{"block drop all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		{"block drop in on en0 all\npass in all flags S/SA keep state\n", pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, CatchAll: 1}},
		{"block return-rst in proto tcp all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1}},
		// tagged는 표시가 붙은 packet에만 맞는다. 전체 차단으로 보면 열린 포트를 막혔다고 보고한다.
		{"block drop in all tagged trusted\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1}},
		{"block drop in log (all) quick all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		{"block drop in all label \"deny\"\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		{"block return in all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		{"block drop in log (to pflog1) all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		{"block drop in log (all, to pflog1) quick all\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		{"block drop in all label \"deny all\" tag foo queue q1\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		// pfctl은 block의 no state를 지우지만, 다른 도구가 만든 규칙 목록에는 남을 수 있다.
		{"block drop in all no state\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1, V4Drops: true, V6Drops: true, CatchAll: 1}},
		// probability는 일부 packet만 막는다.
		{"block drop in all probability 50%\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1}},
		{"block drop in all label\n", pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1}},
		{"scrub-anchor \"/*\" all fragment reassemble\nnat-anchor \"/*\" all\nrdr-anchor \"/*\" all\nanchor \"/*\" all\n", pfInputRules{}},
	}
	for _, tt := range tests {
		if got := parsePFInputRules(tt.text); got != tt.want {
			t.Errorf("%q = %+v, want %+v", tt.text, got, tt.want)
		}
	}
}

func TestParsePFAnchors(t *testing.T) {
	got := parsePFAnchors("  com.apple\n  com.apple/250.ApplicationFirewall\n\n")
	if !reflect.DeepEqual(got, []string{"com.apple", "com.apple/250.ApplicationFirewall"}) {
		t.Fatalf("got %q", got)
	}
}

func TestAuditDarwinFirewall(t *testing.T) {
	tests := []struct {
		name     string
		firewall auditFirewall
		want     Status
		summary  string
	}{
		{"alf off, pf off", darwinAuditFirewall(darwinALFOff, true, false, pfInputRules{}, pfInputRules{}), StatusWarn, T("audit.net.firewall_mac_open")},
		{"alf apps", darwinAuditFirewall(darwinALFApps, false, false, pfInputRules{}, pfInputRules{}), StatusPass, T("audit.net.firewall_alf_apps")},
		{"alf block all", darwinAuditFirewall(darwinALFBlockAll, false, false, pfInputRules{}, pfInputRules{}), StatusPass, T("audit.net.firewall_alf_blocks")},
		{"pf drops", darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, V4Drops: true, V6Drops: true}, pfInputRules{}), StatusPass, T("audit.net.firewall_pf_drops", 2)},
		{"pf block rules", darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{Rules: 1, Blocks: 1, V4: 1, V6: 1}, pfInputRules{}), StatusPass, T("audit.net.firewall_pf_blocks", 1)},
		// pass 규칙만 있으면 pf가 켜져 있어도 아무것도 막지 않는다.
		{"pf pass only", darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{Rules: 1, V4: 1, V6: 1}, pfInputRules{}), StatusWarn, T("audit.net.firewall_mac_open")},
		// anchor 안의 규칙은 최상위 판정을 뒤집을 수 있다.
		{"pf anchors", darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{Rules: 2, Blocks: 1, V4: 2, V6: 2, V4Drops: true, V6Drops: true}, pfInputRules{Rules: 3, CatchAll: 3}), StatusSkip, T("audit.net.pf_anchor_unknown", 3)},
		// pf가 켜져 있어도 규칙에 맞지 않은 트래픽을 통과시키면 막지 않는다.
		{"pf enabled but empty", darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{}, pfInputRules{}), StatusWarn, T("audit.net.firewall_mac_open")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := auditFirewallResult(auditFacts{Firewall: tt.firewall})
			if result.Status != tt.want || result.Summary != tt.summary {
				t.Fatalf("got %s %q", result.Status, result.Summary)
			}
			if len(result.Evidence) == 0 || !strings.Contains(result.Evidence[0].Value, "socketfilterfw  globalstate") {
				t.Fatalf("읽은 값이 근거에 없다: %+v", result.Evidence)
			}
		})
	}
	if pf := darwinAuditFirewall(darwinALFApps, false, false, pfInputRules{}, pfInputRules{}); !strings.Contains(pf.Detail, T("audit.net.pf_unread")) {
		t.Fatalf("pf를 읽지 않았다는 표시가 없다: %q", pf.Detail)
	}
}

func TestAuditExposureDarwin(t *testing.T) {
	sockets := []listenSocket{{Proto: "tcp", Address: "*", Port: 5432, Process: "postgres"}}
	perApp := darwinAuditFirewall(darwinALFApps, false, false, pfInputRules{}, pfInputRules{})
	if result := auditExposure(auditFacts{Listen: sockets, Firewall: perApp}); result.Status != StatusWarn || result.Summary != T("audit.net.exposed_app_filter", "postgres/5432") {
		t.Fatalf("ALF가 앱마다 거르는데 %s %q", result.Status, result.Summary)
	}
	anchored := darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{}, pfInputRules{Rules: 1, CatchAll: 1})
	if result := auditExposure(auditFacts{Listen: sockets, Firewall: anchored}); result.Status != StatusWarn || result.Summary != T("audit.net.exposed_pf_unknown", "postgres/5432") {
		t.Fatalf("pf anchor를 해석하지 않았는데 %s %q", result.Status, result.Summary)
	}
	blocked := darwinAuditFirewall(darwinALFBlockAll, false, false, pfInputRules{}, pfInputRules{})
	if result := auditExposure(auditFacts{Listen: sockets, Firewall: blocked}); result.Status != StatusWarn || result.Summary != T("audit.net.exposed_filtered", "postgres/5432") {
		t.Fatalf("ALF가 모두 막는데 %s %q", result.Status, result.Summary)
	}
	// root가 아니면 launchd나 root process가 연 소켓이 빠진다. 찾지 못한 것을 열린 포트가 없다고 보지 않는다.
	if result := auditExposure(auditFacts{ListenPartial: true}); result.Status != StatusSkip {
		t.Fatalf("일부만 읽었는데 %s %q", result.Status, result.Summary)
	}
	result := auditExposure(auditFacts{Listen: sockets, ListenPartial: true, FirewallErr: errAuditNeedsRoot})
	if result.Status != StatusWarn || !strings.Contains(strings.Join(result.Warnings, "\n"), T("audit.net.listen_partial")) {
		t.Fatalf("일부만 읽었다는 경고가 없다: %s %q", result.Status, result.Warnings)
	}
}

func TestAuditIPv6Darwin(t *testing.T) {
	public := []netip.Addr{netip.MustParseAddr("2603:c020:4000::51")}
	sockets := []listenSocket{{Proto: "tcp", Address: "*", Port: 8080}}
	tests := []struct {
		name     string
		facts    auditFacts
		want     Status
		contains string
	}{
		{"alf apps", auditFacts{Addrs: public, Listen: sockets, Firewall: darwinAuditFirewall(darwinALFApps, false, false, pfInputRules{}, pfInputRules{})}, StatusPass, T("audit.net.ipv6_app_filter")},
		{"alf block all", auditFacts{Addrs: public, Listen: sockets, Firewall: darwinAuditFirewall(darwinALFBlockAll, false, false, pfInputRules{}, pfInputRules{})}, StatusPass, T("audit.net.ipv6_blocks", "socketfilterfw")},
		{"pf blocks inet only", auditFacts{Addrs: public, Listen: sockets, Firewall: darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{Rules: 1, Blocks: 1, V4: 1, V4Drops: true}, pfInputRules{})}, StatusWarn, "pf  enabled"},
		{"pf anchors", auditFacts{Addrs: public, Listen: sockets, Firewall: darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{}, pfInputRules{Rules: 2, CatchAll: 2})}, StatusSkip, T("audit.net.pf_anchor_unknown", 2)},
		{"partial listen", auditFacts{Addrs: public, ListenPartial: true, Firewall: darwinAuditFirewall(darwinALFOff, true, false, pfInputRules{}, pfInputRules{})}, StatusSkip, T("audit.net.listen_partial")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := auditIPv6Open(tt.facts)
			text := result.Summary
			for _, evidence := range result.Evidence {
				text += "\n" + evidence.Value
			}
			if result.Status != tt.want || !strings.Contains(text, tt.contains) {
				t.Fatalf("got %s %q", result.Status, text)
			}
		})
	}
}

func TestMarkAuditUnsupported(t *testing.T) {
	results := []Result{auditResult("proc.preload", StatusPass, "ok"), auditResult("ssh.root_login", StatusWarn, "on")}
	got := markAuditUnsupported(results, darwinAuditUnsupported)
	if got[0].Status != StatusSkip || got[0].Summary != T("audit.skip.unsupported_os") || got[0].Probe != "audit.proc.preload" {
		t.Fatalf("원천이 없는 점검을 판정했다: %+v", got[0])
	}
	if got[1].Status != StatusWarn {
		t.Fatalf("macOS에서 읽는 점검을 지웠다: %+v", got[1])
	}
	for _, id := range darwinAuditUnsupported {
		if !strings.HasPrefix(id, "ctr.") && !slices.Contains(auditCheckIDs, id) {
			t.Errorf("%s는 audit 점검이 아니다", id)
		}
	}
}

func TestAuditIPForwardWithVMContainers(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/var/run/docker.sock", "", 0o600)
	sources := auditSources{root: root, euid: 501, vmContainers: true, ipForwardName: "net.inet.ip.forwarding",
		ipForward: func() (string, error) { return "1", nil },
		listen:    func() ([]listenSocket, error) { return nil, nil },
		owner:     func(fs.FileInfo) (uint32, bool) { return 0, true }}
	facts := collectAuditFacts(context.Background(), sources)
	if facts.ContainerHost != "" {
		t.Fatalf("VM 안의 컨테이너 런타임을 호스트 forwarding의 이유로 보았다: %q", facts.ContainerHost)
	}
	result := auditIPForward(facts)
	if result.Status != StatusWarn || result.Summary != T("audit.net.forward_on_host") || result.Evidence[0].Value != "net.inet.ip.forwarding = 1" {
		t.Fatalf("got %s %q %+v", result.Status, result.Summary, result.Evidence)
	}
}

// macOS 인터넷 공유가 com.apple.internet-sharing/network_isolation anchor에 넣은 규칙이다(macOS 27.0.1, sudo pfctl -a ... -s rules).
// 인터페이스와 주소를 지정한 규칙이라 조건에 맞지 않은 트래픽의 처리를 바꾸지 않는다.
const pfInternetSharingAnchor = `pass quick on bridge102 inet from 192.168.97.0/24 to 192.168.97.0/24 flags any keep state
pass quick on bridge100 inet6 from fd64:9cce:d87a:700e::/64 to fd64:9cce:d87a:700e::/64 flags any keep state
pass quick on lo0 inet from <network_isolation_table_v4> to <network_isolation_table_v4> no state
pass quick on lo0 inet6 from <network_isolation_table_v6> to <network_isolation_table_v6> no state
block drop quick inet from <network_isolation_table_v4> to <network_isolation_table_v4>
block drop quick inet6 from <network_isolation_table_v6> to <network_isolation_table_v6>
`

func TestDarwinFirewallJudgesPastQualifiedAnchorRules(t *testing.T) {
	inside := parsePFInputRules(pfInternetSharingAnchor)
	if inside.Rules != 6 || inside.CatchAll != 0 {
		t.Fatalf("anchor = %+v", inside)
	}
	firewall := darwinAuditFirewall(darwinALFOff, true, true, pfInputRules{}, inside)
	if firewall.PFUnknown {
		t.Fatal("조건이 붙은 anchor 규칙 때문에 pf를 판정하지 않았다")
	}
	result := auditFirewallResult(auditFacts{Firewall: firewall})
	if result.Status != StatusWarn || result.Summary != T("audit.net.firewall_mac_open") {
		t.Fatalf("got %s %q", result.Status, result.Summary)
	}
	if result.Next != "sudo /usr/libexec/ApplicationFirewall/socketfilterfw --setglobalstate on" {
		t.Fatalf("열린 방화벽의 next가 방화벽을 켜지 않는다: %q", result.Next)
	}
	sockets := []listenSocket{{Proto: "tcp", Address: "*", Port: 5900, Process: "launchd"}}
	if result := auditExposure(auditFacts{Listen: sockets, Firewall: firewall}); result.Status != StatusFail {
		t.Fatalf("열린 vnc = %s %q", result.Status, result.Summary)
	}
}

// darwinPersistSources는 macOS 연결과 같은 원천이다. launchdProgram은 plutil 대신 경로마다 정한 값을 돌려준다.
func darwinPersistSources(root string, programs map[string]string) auditSources {
	return auditSources{root: root, euid: 501, persistPaths: &darwinAuditPersist,
		accounts: auditAccountSource{label: "dscl", loginUID: darwinLoginUID, external: func() string { return "" },
			read: func() ([]auditPasswd, error) {
				return []auditPasswd{{Name: "dev", UID: 501, Home: "/Users/dev", Shell: "/bin/zsh"}}, nil
			}},
		launchdProgram: func(path string) (string, error) {
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return "", err
			}
			if program, ok := programs["/"+relative]; ok {
				return program, nil
			}
			return "", errors.New("plutil: invalid property list")
		}}
}

func writeAuditFileAt(t *testing.T, root, path string, at time.Time) {
	t.Helper()
	writeAuditFile(t, root, path, "x\n", 0o644)
	if err := os.Chtimes(filepath.Join(root, path), at, at); err != nil {
		t.Fatal(err)
	}
}

func TestAuditPersistChangedDarwinPaths(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	for _, path := range []string{"/Library/LaunchDaemons/com.evil.agent.plist", "/Library/LaunchAgents/com.app.update.plist",
		"/Users/dev/Library/LaunchAgents/com.dev.sync.plist", "/usr/lib/cron/tabs/root", "/etc/periodic/daily/999.local",
		"/etc/sudoers.d/dev", "/etc/zshrc", "/Users/dev/.zshrc",
		// SIP가 보호하는 위치와 Linux에만 있는 위치는 macOS에서 읽지 않는다.
		"/System/Library/LaunchDaemons/com.apple.fake.plist", "/etc/crontab", "/etc/cron.d/job"} {
		writeAuditFileAt(t, root, path, now.Add(-time.Hour))
	}
	writeAuditFileAt(t, root, "/Library/LaunchDaemons/com.old.plist", now.Add(-30*24*time.Hour))
	// dpkg 목록이 있어도 macOS에서는 업그레이드로 거르지 않는다.
	writeAuditFileAt(t, root, "/var/lib/dpkg/info/sudo.list", now.Add(-time.Hour))
	writeAuditFile(t, root, "/var/lib/dpkg/info/sudo.list", "/etc/sudoers.d/dev\n", 0o644)

	sources := darwinPersistSources(root, map[string]string{"/Library/LaunchDaemons/com.evil.agent.plist": "/tmp/.x/agent"})
	facts := auditFacts{Root: true, Now: now, Mac: &auditMac{}, LoginErr: fs.ErrNotExist, Passwd: []auditPasswd{
		{Name: "root", UID: 0, Home: "/var/root", Shell: "/bin/sh"},
		{Name: "dev", UID: 501, Home: "/Users/dev", Shell: "/bin/zsh"},
		{Name: "_www", UID: 70, Home: "/Library/WebServer", Shell: "/usr/bin/false"},
	}}
	collectAuditPersist(sources, &facts)
	var paths []string
	for _, file := range facts.Persist.Files {
		paths = append(paths, file.Path)
	}
	slices.Sort(paths)
	want := []string{"/Library/LaunchAgents/com.app.update.plist", "/Library/LaunchDaemons/com.evil.agent.plist", "/Users/dev/.zshrc",
		"/Users/dev/Library/LaunchAgents/com.dev.sync.plist", "/etc/periodic/daily/999.local", "/etc/sudoers.d/dev", "/etc/zshrc", "/usr/lib/cron/tabs/root"}
	if !reflect.DeepEqual(paths, want) || facts.Persist.Upgraded != 0 {
		t.Fatalf("paths = %q, upgraded = %d", paths, facts.Persist.Upgraded)
	}
	for _, path := range darwinAuditPersist.dirs {
		if strings.HasPrefix(path, "/System/") {
			t.Fatalf("SIP가 보호하는 %s를 읽는다", path)
		}
	}

	result := auditPersistChanged(facts)
	if result.Status != StatusWarn || result.Summary != T("audit.persist.changed_bad", len(want)) || len(result.Warnings) != 0 {
		t.Fatalf("result = %+v", result)
	}
	evidence := result.Evidence[0].Value
	if !strings.Contains(evidence, "/Library/LaunchDaemons/com.evil.agent.plist\n"+auditDetailPrefix+T("audit.ssh.key_changed_at", auditLoginTime(now.Add(-time.Hour)))+"\n"+
		auditDetailPrefix+T("audit.persist.program", "/tmp/.x/agent")+"\n") {
		t.Fatalf("plist가 실행하는 프로그램이 근거에 없다: %q", evidence)
	}
	// plist를 읽지 못하면 프로그램 줄만 빠진다.
	if !strings.Contains(evidence, "/Library/LaunchAgents/com.app.update.plist\n"+auditDetailPrefix+T("audit.ssh.key_changed_at", auditLoginTime(now.Add(-time.Hour)))+"\n/") {
		t.Fatalf("읽지 못한 plist의 근거 = %q", evidence)
	}
	for _, line := range []string{T("audit.ssh.key_no_login"), T("audit.proc.lib_no_package"), "dpkg"} {
		if strings.Contains(evidence, line) {
			t.Fatalf("macOS 근거에 %q가 있다: %q", line, evidence)
		}
	}
	if result.Next != "ls -laT "+quoteLocalShellWord(facts.Persist.Files[0].Path) {
		t.Fatalf("next = %q", result.Next)
	}
}

// wtmp가 없는 macOS에서 collectAuditFacts를 거쳐도 바뀌기 전 로그인 줄을 만들지 않는다.
func TestAuditPersistChangedDarwinWithoutWtmp(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	writeAuditFileAt(t, root, "/Users/dev/Library/LaunchAgents/com.dev.sync.plist", now.Add(-time.Hour))
	sources := darwinPersistSources(root, map[string]string{"/Users/dev/Library/LaunchAgents/com.dev.sync.plist": "/Users/dev/bin/sync"})
	sources.listen = func() ([]listenSocket, error) { return nil, nil }
	sources.ipForward = func() (string, error) { return "0", nil }
	sources.owner = func(fs.FileInfo) (uint32, bool) { return 0, true }
	sources.macTool = func(context.Context, string, ...string) (string, string, error) { return "", "", nil }
	facts := collectAuditFacts(context.Background(), sources)
	if facts.LoginErr == nil {
		t.Fatal("wtmp가 없는데 로그인 기록을 읽었다")
	}
	result := auditPersistChanged(facts)
	want := "/Users/dev/Library/LaunchAgents/com.dev.sync.plist\n" + auditDetailPrefix + T("audit.ssh.key_changed_at", auditLoginTime(facts.Persist.Files[0].Changed)) + "\n" +
		auditDetailPrefix + T("audit.persist.program", "/Users/dev/bin/sync")
	if result.Status != StatusWarn || result.Evidence[0].Value != want {
		t.Fatalf("evidence = %q, want %q", result.Evidence[0].Value, want)
	}
	if !slices.Contains(result.Warnings, T("audit.persist.not_root_mac")) {
		t.Fatalf("warnings = %q", result.Warnings)
	}
}

func TestAuditPersistChangedDarwinLeavesLinux(t *testing.T) {
	wantFiles := []string{"/etc/crontab", "/etc/rc.local", "/etc/profile", "/etc/bash.bashrc", "/etc/environment", "/etc/ld.so.conf", "/etc/sudoers", "/etc/ssh/sshd_config"}
	wantDirs := []string{"/etc/cron.d", "/etc/cron.hourly", "/etc/cron.daily", "/etc/cron.weekly", "/etc/cron.monthly",
		"/var/spool/cron", "/etc/systemd/system", "/etc/init.d", "/etc/profile.d", "/etc/ld.so.conf.d", "/etc/sudoers.d",
		"/etc/pam.d", "/etc/udev/rules.d", "/etc/update-motd.d", "/etc/ssh/sshd_config.d", "/etc/xdg/autostart"}
	if !slices.Equal(auditPersistFiles, wantFiles) || !slices.Equal(auditPersistDirs, wantDirs) ||
		!slices.Equal(auditPersistHomeDirs, []string{".config/systemd/user", ".config/autostart"}) {
		t.Fatalf("Linux 목록이 바뀌었다: %q %q %q", auditPersistFiles, auditPersistDirs, auditPersistHomeDirs)
	}
	root := t.TempDir()
	now := time.Now()
	writeAuditFileAt(t, root, "/etc/crontab", now.Add(-time.Hour))
	writeAuditFileAt(t, root, "/Library/LaunchDaemons/com.evil.agent.plist", now.Add(-time.Hour))
	called := false
	facts := auditFacts{Now: now}
	collectAuditPersist(auditSources{root: root, launchdProgram: func(string) (string, error) { called = true; return "", nil }}, &facts)
	if len(facts.Persist.Files) != 1 || facts.Persist.Files[0].Path != "/etc/crontab" || called {
		t.Fatalf("files = %+v, plist read = %t", facts.Persist.Files, called)
	}
	result := auditPersistChanged(facts)
	if !strings.Contains(result.Evidence[0].Value, T("audit.proc.lib_no_package")) || result.Next != "ls -la --time-style=full-iso /etc/crontab" ||
		!slices.Contains(result.Warnings, T("audit.persist.not_root")) {
		t.Fatalf("Linux 결과가 바뀌었다: %+v", result)
	}
}

func TestAuditPersistChangedDarwinPlistProgram(t *testing.T) {
	for _, test := range []struct {
		plist map[string]any
		want  string
	}{
		{map[string]any{"Program": "/usr/local/bin/agent", "ProgramArguments": []any{"/bin/sh", "-c", "x"}}, "/usr/local/bin/agent"},
		{map[string]any{"ProgramArguments": []any{"/Applications/App.app/Contents/MacOS/helper", "--daemon"}}, "/Applications/App.app/Contents/MacOS/helper"},
		{map[string]any{"Label": "com.empty"}, ""},
	} {
		if got := launchdPlistProgram(test.plist); got != test.want {
			t.Errorf("launchdPlistProgram(%v) = %q, want %q", test.plist, got, test.want)
		}
	}
}

func TestAuditMacPlatformOutputs(t *testing.T) {
	const sipCustom = "System Integrity Protection status: unknown (Custom Configuration).\n\nConfiguration:\n\tApple Internal: disabled\n\tKext Signing: disabled\n\tFilesystem Protections: enabled\n\tDebugging Restrictions: enabled"
	for _, test := range []struct {
		name    string
		tool    string
		stdout  string
		err     error
		status  Status
		summary string
		next    string
	}{
		{"sip enabled", "csrutil", "System Integrity Protection status: enabled.\n", nil, StatusPass, T("audit.mac.sip_on"), ""},
		{"sip disabled", "csrutil", "System Integrity Protection status: disabled.\n", nil, StatusWarn, T("audit.mac.sip_off"), "csrutil status"},
		{"sip custom", "csrutil", sipCustom, nil, StatusWarn, T("audit.mac.sip_custom"), "csrutil status"},
		{"sip unknown", "csrutil", "csrutil: This tool needs to be executed from Recovery OS.\nsecond line\n", nil, StatusSkip,
			T("audit.mac.unknown", "csrutil", "csrutil: This tool needs to be executed from Recovery OS."), ""},
		{"sip missing", "csrutil", "", &fs.PathError{Op: "fork/exec", Path: "/usr/bin/csrutil", Err: fs.ErrNotExist}, StatusSkip,
			T("audit.skip.unreadable", "csrutil", "fork/exec /usr/bin/csrutil: file does not exist"), ""},
		{"sip timeout", "csrutil", "", context.DeadlineExceeded, StatusSkip, T("audit.skip.unreadable", "csrutil", "context deadline exceeded"), ""},
		{"gatekeeper enabled", "spctl", "assessments enabled\n", nil, StatusPass, T("audit.mac.gatekeeper_on"), ""},
		// spctl은 Gatekeeper가 꺼져 있으면 0이 아닌 코드로 끝난다.
		{"gatekeeper disabled", "spctl", "assessments disabled\n", errors.New("exit status 1"), StatusWarn, T("audit.mac.gatekeeper_off"), "spctl --status"},
		{"gatekeeper unknown", "spctl", "assessments unknown\n", nil, StatusSkip, T("audit.mac.unknown", "spctl", "assessments unknown"), ""},
		{"gatekeeper missing", "spctl", "", &fs.PathError{Op: "fork/exec", Path: "/usr/sbin/spctl", Err: fs.ErrNotExist}, StatusSkip,
			T("audit.skip.unreadable", "spctl", "fork/exec /usr/sbin/spctl: file does not exist"), ""},
		{"gatekeeper timeout", "spctl", "", context.DeadlineExceeded, StatusSkip, T("audit.skip.unreadable", "spctl", "context deadline exceeded"), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var called []string
			run := func(_ context.Context, name string, args ...string) (string, string, error) {
				called = append(called, name+" "+strings.Join(args, " "))
				if strings.HasSuffix(name, "/"+test.tool) {
					return test.stdout, "", test.err
				}
				return "", "", errors.New("not this tool")
			}
			mac := collectAuditMac(context.Background(), run)
			if !slices.Equal(called, []string{"/usr/bin/csrutil status", "/usr/sbin/spctl --status"}) {
				t.Fatalf("called = %q", called)
			}
			result := auditMacSIP(*mac)
			if test.tool == "spctl" {
				result = auditMacGatekeeper(*mac)
			}
			if result.Status != test.status || result.Summary != test.summary || result.Next != test.next {
				t.Fatalf("got %s %q next %q", result.Status, result.Summary, result.Next)
			}
			if test.status != StatusSkip && (len(result.Evidence) != 1 || !strings.Contains(result.Evidence[0].Value, strings.TrimSpace(strings.SplitN(test.stdout, "\n", 2)[0]))) {
				t.Fatalf("evidence = %+v", result.Evidence)
			}
			if test.name == "sip custom" && (strings.Contains(result.Evidence[0].Value, "\t") || !strings.Contains(result.Evidence[0].Value, "Kext Signing: disabled")) {
				t.Fatalf("사용자 지정 설정의 근거 = %q", result.Evidence[0].Value)
			}
		})
	}
}

func TestAuditMacPlatformOnlyOnMac(t *testing.T) {
	for _, result := range evaluateAudit(auditFacts{}) {
		if strings.HasPrefix(result.Probe, "audit.mac.") {
			t.Fatalf("macOS가 아닌데 %s를 냈다", result.Probe)
		}
	}
	var ids []string
	for _, result := range evaluateAudit(auditFacts{Mac: &auditMac{}}) {
		if strings.HasPrefix(result.Probe, "audit.mac.") {
			ids = append(ids, strings.TrimPrefix(result.Probe, "audit."))
		}
	}
	if !slices.Equal(ids, []string{"mac.sip", "mac.gatekeeper"}) {
		t.Fatalf("mac ids = %q", ids)
	}
	// mac.*는 macOS에서 실행하는 점검이라 unsupported로 지우지 않는다.
	results := markAuditUnsupported(evaluateAudit(auditFacts{Mac: &auditMac{SIP: auditMacTool{Output: "System Integrity Protection status: enabled."}}}), darwinAuditUnsupported)
	for _, result := range results {
		if result.Probe == "audit.mac.sip" && result.Status != StatusPass {
			t.Fatalf("mac.sip = %+v", result)
		}
		if result.Probe == "audit.persist.changed" && result.Summary == T("audit.skip.unsupported_os") {
			t.Fatal("macOS에서 persist.changed를 skip했다")
		}
	}
	// hostAuditSources가 macOS에서 채우는 원천으로 collectAuditFacts가 Mac을 채운다.
	sources := auditSources{root: t.TempDir(), euid: 501, listen: func() ([]listenSocket, error) { return nil, nil },
		ipForward: func() (string, error) { return "0", nil }, owner: func(fs.FileInfo) (uint32, bool) { return 0, true }}
	if facts := collectAuditFacts(context.Background(), sources); facts.Mac != nil {
		t.Fatal("macTool이 없는데 Mac을 채웠다")
	}
	sources.macTool = func(context.Context, string, ...string) (string, string, error) {
		return "assessments enabled", "", nil
	}
	if facts := collectAuditFacts(context.Background(), sources); facts.Mac == nil || facts.Mac.Gatekeeper.Output != "assessments enabled" {
		t.Fatalf("Mac = %+v", facts.Mac)
	}
}

func TestAuditMacPlatformReadsStatusFromStderr(t *testing.T) {
	for _, test := range []struct {
		stderr string
		err    error
		status Status
	}{
		// spctl은 상태 문구를 stderr로만 내고 0이 아닌 코드로 끝날 수 있다.
		{"assessments disabled\n", errors.New("exit status 1"), StatusWarn},
		{"assessments enabled\n", nil, StatusPass},
	} {
		run := func(_ context.Context, name string, _ ...string) (string, string, error) {
			if strings.HasSuffix(name, "/spctl") {
				return "", test.stderr, test.err
			}
			return "System Integrity Protection status: enabled.\n", "", nil
		}
		result := auditMacGatekeeper(*collectAuditMac(context.Background(), run))
		if result.Status != test.status || len(result.Evidence) != 1 || !strings.Contains(result.Evidence[0].Value, strings.TrimSpace(test.stderr)) {
			t.Fatalf("stderr %q = %+v", test.stderr, result)
		}
	}
}
