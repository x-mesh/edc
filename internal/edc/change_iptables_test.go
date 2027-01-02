package edc

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// tableIPTables는 iptables-restore처럼 입력에 있는 표만 바꾼다. 한 번 생긴 표는 비워도 save에 남는다.
type tableIPTables struct {
	fakeChangeRunner
	tables map[string]string
}

func (firewall *tableIPTables) saveIPTables(context.Context) (string, error) {
	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(firewall.tables)) {
		out.WriteString("*" + name + "\n" + firewall.tables[name] + "COMMIT\n")
	}
	return out.String(), nil
}

func (firewall *tableIPTables) runInput(_ context.Context, input []byte, _ string, args ...string) (string, error) {
	if slices.Contains(args, "--test") {
		return "", nil
	}
	for _, part := range strings.SplitAfter(string(input), "COMMIT\n") {
		if part == "" {
			continue
		}
		name, body, ok := strings.Cut(strings.TrimPrefix(part, "*"), "\n")
		if !ok || !strings.HasPrefix(part, "*") || !strings.HasSuffix(body, "COMMIT\n") {
			return "", fmt.Errorf("iptables-restore: bad input %q", part)
		}
		firewall.tables[name] = strings.TrimSuffix(body, "COMMIT\n")
	}
	return "", nil
}

var iptablesTestTables = map[string][2]string{
	"filter": {
		":INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\n-A INPUT -s 198.51.100.1/32 -j ACCEPT\n",
		":INPUT DROP [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\n:EDCNEW - [0:0]\n-A INPUT -s 192.0.2.1/32 -j EDCNEW\n-A EDCNEW -j DROP\n",
	},
	"nat": {
		":PREROUTING ACCEPT [0:0]\n:INPUT ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\n:POSTROUTING ACCEPT [0:0]\n-A POSTROUTING -s 10.9.1.0/24 -j MASQUERADE\n",
		":PREROUTING ACCEPT [0:0]\n:INPUT ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\n:POSTROUTING ACCEPT [0:0]\n-A POSTROUTING -s 10.9.2.0/24 -j MASQUERADE\n",
	},
}

func iptablesTestRules(version int, names ...string) string {
	var out strings.Builder
	for _, name := range names {
		out.WriteString("*" + name + "\n" + iptablesTestTables[name][version] + "COMMIT\n")
	}
	return out.String()
}

// changeIPTablesAndRollBack은 apply가 저장하는 것과 같은 상태를 파일로 쓰고, 그 파일을 읽어 되돌린다.
func changeIPTablesAndRollBack(t *testing.T, runner changeRunner, rules string) (before, applied, after string) {
	t.Helper()
	ctx := context.Background()
	save := func() string {
		t.Helper()
		text, err := runner.saveIPTables(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	before = save()
	snapshot := changeSnapshot{SchemaVersion: changeStateSchemaVersion, RunID: "run1", CreatedAt: time.Now().UTC(), Kind: changeKindIPTables, Data: []byte(before), AppliedData: []byte(rules), UnitName: changeUnitName("run1"), Seconds: 120}
	if err := applyChange(ctx, runner, changeInput{kind: changeKindIPTables}, snapshot); err != nil {
		t.Fatal(err)
	}
	applied = save()
	snapshot.AppliedState = []byte(applied)
	path := filepath.Join(t.TempDir(), "change.json")
	if err := writeChangeState(path, snapshot); err != nil {
		t.Fatal(err)
	}
	read, err := readChangeState(path)
	if err != nil {
		t.Fatalf("read the saved state: %v", err)
	}
	if err := rollbackChange(ctx, runner, read); err != nil {
		t.Fatalf("rollback: %v\n%s", err, save())
	}
	return before, applied, save()
}

var iptablesTableSets = [][]string{nil, {"filter"}, {"nat"}, {"filter", "nat"}}

func TestIPTablesRollbackClearsTablesThatTheBaselineLacks(t *testing.T) {
	for _, old := range iptablesTableSets {
		for _, changed := range iptablesTableSets[1:] {
			t.Run(fmt.Sprint(old, "to", changed), func(t *testing.T) {
				firewall := &tableIPTables{tables: map[string]string{}}
				for _, name := range old {
					firewall.tables[name] = iptablesTestTables[name][0]
				}
				_, applied, after := changeIPTablesAndRollBack(t, firewall, iptablesTestRules(1, changed...))
				if !strings.Contains(applied, "192.0.2.1/32") && !strings.Contains(applied, "10.9.2.0/24") {
					t.Fatalf("the change was not applied: %s", applied)
				}
				for _, gone := range []string{"DROP", "EDCNEW", "192.0.2.1/32", "10.9.2.0/24"} {
					if strings.Contains(after, gone) {
						t.Errorf("rollback left %s:\n%s", gone, after)
					}
				}
				for _, name := range old {
					if firewall.tables[name] != iptablesTestTables[name][0] {
						t.Errorf("%s = %q, want the baseline", name, firewall.tables[name])
					}
				}
			})
		}
	}
}

func TestReadChangeStateRejectsIPTablesStateWithoutABaseline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "change.json")
	snapshot := changeSnapshot{SchemaVersion: changeStateSchemaVersion, RunID: "run1", CreatedAt: time.Now().UTC(), Kind: changeKindIPTables, AppliedData: []byte("rules"), UnitName: changeUnitName("run1"), Seconds: 120}
	if err := writeChangeState(path, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := readChangeState(path); err == nil {
		t.Fatal("a state without saved rules must be rejected")
	}
}

func TestCanonicalIPTablesKeepsWhatChangesTheFirewall(t *testing.T) {
	base := iptablesTestRules(0, "filter", "nat")
	if got := canonicalIPTables(iptablesTestRules(0, "nat", "filter") + "*mangle\n:INPUT ACCEPT [7:9]\nCOMMIT\n"); got != canonicalIPTables(base) {
		t.Errorf("table order or an empty table changed the result:\n%s", got)
	}
	for name, text := range map[string]string{
		"policy":       strings.Replace(base, ":INPUT ACCEPT", ":INPUT DROP", 1),
		"user chain":   strings.Replace(base, "-A INPUT", ":EXTRA - [0:0]\n-A INPUT", 1),
		"rule":         strings.Replace(base, "198.51.100.1/32", "198.51.100.2/32", 1),
		"missing rule": strings.Replace(base, "-A INPUT -s 198.51.100.1/32 -j ACCEPT\n", "", 1),
		"rule order":   strings.Replace(base, "-A INPUT -s 198.51.100.1/32 -j ACCEPT\n", "-A INPUT -j DROP\n-A INPUT -s 198.51.100.1/32 -j ACCEPT\n", 1),
		"other table":  strings.Replace(base, "*nat", "*raw", 1),
	} {
		if canonicalIPTables(text) == canonicalIPTables(base) {
			t.Errorf("a changed %s looks the same", name)
		}
	}
	first := strings.Replace(base, "-A INPUT", "-A INPUT -j DROP\n-A INPUT", 1)
	last := strings.Replace(base, "-j ACCEPT\nCOMMIT", "-j ACCEPT\n-A INPUT -j DROP\nCOMMIT", 1)
	if canonicalIPTables(first) == canonicalIPTables(last) {
		t.Error("the order of rules in a chain must count")
	}
}
