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

// 실제 iptables로 되돌린다. host의 방화벽을 건드리지 않도록 시험 binary를 새 network namespace에서 다시 실행하고,
// 안쪽에서는 환경 변수를 믿지 않고, namespace가 PID 1과 다르고 규칙이 하나도 없을 때만 iptables를 부른다.
func TestIPTablesRollbackWithRealIPTables(t *testing.T) {
	if os.Getenv(iptablesNamespaceEnv) == "" {
		if os.Geteuid() != 0 {
			t.Skip("a new network namespace needs root")
		}
		for _, name := range []string{"unshare", "iptables-save", "iptables-restore"} {
			if _, err := exec.LookPath(name); err != nil {
				t.Skip(name + " is not installed")
			}
		}
		command := exec.Command("unshare", "-n", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		command.Env = append(os.Environ(), iptablesNamespaceEnv+"=1")
		output, err := command.CombinedOutput()
		if err != nil || strings.Contains(string(output), "--- SKIP") || !strings.Contains(string(output), "--- PASS: "+t.Name()) {
			t.Fatalf("in a new network namespace: %v\n%s", err, output)
		}
		return
	}
	runner := systemChangeRunner{}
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
	if rules, err := runner.saveIPTables(context.Background()); err != nil || canonicalIPTables(rules) != "" {
		t.Fatalf("the network namespace is not new: %v\n%s", err, rules)
	}
	restore := func(t *testing.T, rules string) {
		t.Helper()
		if output, err := runner.runInput(context.Background(), []byte(rules), "iptables-restore"); err != nil {
			t.Fatalf("iptables-restore: %v: %s", err, output)
		}
	}
	check := func(t *testing.T, rules string) {
		t.Helper()
		before, applied, after := changeIPTablesAndRollBack(t, runner, rules)
		if canonicalIPTables(applied) == canonicalIPTables(before) {
			t.Fatal("the change was not applied")
		}
		if canonicalIPTables(after) != canonicalIPTables(before) {
			t.Fatalf("after = %d bytes, want the baseline of %d bytes", len(after), len(before))
		}
	}
	// 표는 한 번 생기면 남으므로, 표가 하나도 없는 처음 상태를 먼저 본다.
	t.Run("no rules", func(t *testing.T) { check(t, iptablesTestRules(1, "filter", "nat")) })
	t.Run("filter only", func(t *testing.T) {
		restore(t, iptablesTestRules(0, "filter"))
		check(t, iptablesTestRules(1, "nat"))
	})
	// run의 출력 상한인 1 MiB를 넘는 규칙이다.
	t.Run("rules over 1 MiB", func(t *testing.T) {
		var rules strings.Builder
		rules.WriteString("*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\n")
		for index := range 6000 {
			fmt.Fprintf(&rules, "-A INPUT -s 10.1.%d.%d/32 -m comment --comment %q -j ACCEPT\n", index/256, index%256, strings.Repeat("baseline ", 20))
		}
		rules.WriteString("COMMIT\n")
		if rules.Len() <= probeOutputLimit {
			t.Fatalf("rules = %d bytes, want more than %d", rules.Len(), probeOutputLimit)
		}
		restore(t, rules.String())
		check(t, iptablesTestRules(1, "filter"))
	})
}
