package edc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const iptablesNamespaceEnv = "EDC_TEST_IPTABLES_INSIDE"

// 실제 iptables로 되돌린다. host의 방화벽을 건드리지 않도록 사례마다 시험 binary를 새 network namespace에서 다시
// 실행한다. 표는 한 번 생기면 비워도 남으므로, namespace를 함께 쓰면 표가 없던 상태를 다시 만들 수 없다.
func TestIPTablesRollbackWithRealIPTables(t *testing.T) {
	inside := os.Getenv(iptablesNamespaceEnv) != ""
	if !inside {
		if os.Geteuid() != 0 {
			t.Skip("a new network namespace needs root")
		}
		for _, name := range []string{"unshare", "iptables-save", "iptables-restore"} {
			if _, err := exec.LookPath(name); err != nil {
				t.Skip(name + " is not installed")
			}
		}
	}
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"no_rules", testIPTablesRollbackWithoutRules},
		{"filter_only", testIPTablesRollbackOfANewTable},
		{"rules_over_1_MiB", testIPTablesRollbackOfManyRules},
	} {
		t.Run(test.name, func(t *testing.T) {
			if inside {
				requireNewIPTablesNamespace(t)
				test.run(t)
				return
			}
			parent, _, _ := strings.Cut(t.Name(), "/")
			command := exec.Command("unshare", "-n", os.Args[0], "-test.run=^"+parent+"$/^"+test.name+"$", "-test.v")
			command.Env = append(os.Environ(), iptablesNamespaceEnv+"=1")
			output, err := command.CombinedOutput()
			if err != nil || strings.Contains(string(output), "--- SKIP") || !strings.Contains(string(output), "--- PASS: "+t.Name()) {
				t.Fatalf("in a new network namespace: %v\n%s", err, output)
			}
		})
	}
}

// requireNewIPTablesNamespace는 환경 변수를 믿지 않고, namespace가 PID 1과 다르고 표가 하나도 없을 때만 지나간다.
func requireNewIPTablesNamespace(t *testing.T) {
	t.Helper()
	namespace, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	host, err := os.Readlink("/proc/1/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	if namespace == host {
		t.Fatal("still in the network namespace of the host")
	}
	if rules := realIPTablesSave(t); canonicalIPTables(rules) != "" {
		t.Fatalf("the network namespace is not new:\n%s", rules)
	}
}

// realIPTablesSave는 시험 대상인 saveIPTables를 거치지 않고 읽는다.
func realIPTablesSave(t *testing.T) string {
	t.Helper()
	output, err := exec.Command("iptables-save").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}

func restoreRealIPTables(t *testing.T, rules string) {
	t.Helper()
	if output, err := (systemChangeRunner{}).runInput(context.Background(), []byte(rules), "iptables-restore"); err != nil {
		t.Fatalf("iptables-restore: %v: %s", err, output)
	}
}

// checkRealIPTablesRollback은 되돌린 결과를 따로 읽은 기준과 비교하고, 변경 전과 적용 후의 출력을 돌려준다.
func checkRealIPTablesRollback(t *testing.T, rules string) (before, applied string) {
	t.Helper()
	want := realIPTablesSave(t)
	before, applied, _ = changeIPTablesAndRollBack(t, systemChangeRunner{}, rules)
	if canonicalIPTables(before) != canonicalIPTables(want) {
		t.Fatalf("the saved baseline has %d bytes, want %d", len(before), len(want))
	}
	if canonicalIPTables(applied) == canonicalIPTables(want) {
		t.Fatal("the change was not applied")
	}
	if after := realIPTablesSave(t); canonicalIPTables(after) != canonicalIPTables(want) {
		t.Fatalf("after = %d bytes, want the baseline of %d bytes", len(after), len(want))
	}
	return before, applied
}

func testIPTablesRollbackWithoutRules(t *testing.T) {
	checkRealIPTablesRollback(t, iptablesTestRules(1, "filter", "nat"))
}

func testIPTablesRollbackOfANewTable(t *testing.T) {
	restoreRealIPTables(t, iptablesTestRules(0, "filter"))
	before, applied := checkRealIPTablesRollback(t, iptablesTestRules(1, "nat"))
	// iptables-legacy는 표를 읽기만 해도 만들 수 있다. 그때는 이 사례가 없던 표를 더하는 경우가 아니다.
	if strings.Contains(before, "*nat") || !strings.Contains(applied, "*nat") {
		t.Fatalf("the change must add the nat table\nbefore:\n%s\napplied:\n%s", before, applied)
	}
}

// run의 출력 상한인 1 MiB를 넘는 규칙이다.
func testIPTablesRollbackOfManyRules(t *testing.T) {
	const count = 6000
	var rules strings.Builder
	rules.WriteString("*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\n")
	for index := range count {
		fmt.Fprintf(&rules, "-A INPUT -s 10.1.%d.%d/32 -m comment --comment %q -j ACCEPT\n", index/256, index%256, strings.Repeat("baseline ", 20))
	}
	rules.WriteString("COMMIT\n")
	restoreRealIPTables(t, rules.String())
	before, _ := checkRealIPTablesRollback(t, iptablesTestRules(1, "filter"))
	if len(before) <= probeOutputLimit {
		t.Fatalf("the saved baseline has %d bytes, want more than %d", len(before), probeOutputLimit)
	}
	for name, text := range map[string]string{"saved baseline": before, "restored firewall": realIPTablesSave(t)} {
		if got := strings.Count(text, "\n-A INPUT -s 10.1."); got != count {
			t.Errorf("the %s has %d rules, want %d", name, got, count)
		}
	}
}
