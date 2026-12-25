package edc

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func dnsOutputRows() []dnsCompareRow {
	ttl := uint32(264)
	ipv6 := []string{"2001:db8::10", "2001:db8::11"}
	return []dnsCompareRow{
		{Resolver: "system", Status: "ok", IPv6: ipv6},
		{Resolver: "1.1.1.1", Status: "ok", IPv4: []string{"192.0.2.10", "192.0.2.11"}, IPv6: ipv6, TTLSeconds: &ttl},
	}
}

func TestDNSCompareTableGroupsByRecordType(t *testing.T) {
	want := "IPv4 (A)     " + T("observe.dns_compare.differs") + "\n" +
		"  system   " + T("observe.dns_compare.none") + "\n" +
		"  1.1.1.1  192.0.2.10, 192.0.2.11\n" +
		"IPv6 (AAAA)  " + T("observe.dns_compare.same") + "\n" +
		"  2001:db8::10, 2001:db8::11\n" +
		"TTL          1.1.1.1 264s"
	if got := dnsCompareTable(dnsOutputRows()); got != want {
		t.Fatalf("table:\n%s\nwant:\n%s", got, want)
	}
}

func TestDNSCompareSummaryNamesDifferences(t *testing.T) {
	rows := dnsOutputRows()
	if got := dnsCompareSummary("example.test", rows, false); !strings.HasSuffix(got, "IPv4 (A)") {
		t.Errorf("differing summary = %q", got)
	}
	if got := dnsCompareSummary("example.test", rows[:1], true); got != T("observe.dns_compare.same_summary", "example.test", 1) {
		t.Errorf("same summary = %q", got)
	}
	failed := append(rows[1:], dnsCompareRow{Resolver: "192.0.2.53", Status: "timeout", Error: "i/o timeout"})
	if got := dnsCompareSummary("example.test", failed, false); !strings.HasSuffix(got, ": 192.0.2.53 timeout") {
		t.Errorf("failed summary = %q", got)
	}
	if table := dnsCompareTable(failed); !strings.Contains(table, "192.0.2.53 timeout · i/o timeout") || strings.Contains(table, T("observe.dns_compare.differs")) {
		t.Errorf("failed table = %q", table)
	}
}

func TestRichDNSAnswersWrapsAndRedacts(t *testing.T) {
	result := Result{Probe: "dns.compare", Status: StatusWarn, Metrics: map[string]interface{}{"rows": dnsOutputRows()}}
	const width = 32
	lines := richDNSAnswers(result, "rows", width)
	text := ansi.Strip(strings.Join(lines, "\n"))
	for _, line := range lines[1:] {
		if ansi.StringWidth(line) > width {
			t.Errorf("line is wider than %d: %q", width, ansi.Strip(line))
		}
	}
	for _, address := range []string{"192.0.2.10", "192.0.2.11", "2001:db8::10", "2001:db8::11"} {
		if !strings.Contains(text, address) {
			t.Errorf("%s is missing:\n%s", address, text)
		}
	}
	report := buildReport("test", time.Now(), nil, []Result{result}, true)
	redacted := strings.Join(richDNSAnswers(report.Results[0], "rows", 100), "\n")
	if strings.Contains(redacted, "192.0.2.1") || !strings.Contains(redacted, "<ip:") {
		t.Errorf("redacted = %q", redacted)
	}
	if lines := richDNSAnswers(Result{Probe: "dns.lookup"}, "answers", 80); lines != nil {
		t.Errorf("result without answers = %q", lines)
	}
}

func TestDNSSubcommandHint(t *testing.T) {
	for _, test := range []struct{ word, want string }{
		{"example.test", "edc dns lookup example.test"},
		{"2001:db8::1", "edc dns compare 2001:db8::1"},
		{"lokup", "edc dns lookup <host>"},
		{"a.b;rm", "edc dns lookup <host>"},
		{"--resolver", "edc dns lookup <host>"},
	} {
		var output strings.Builder
		printDNSSubcommandHint(&output, test.word)
		if !strings.Contains(output.String(), test.want) {
			t.Errorf("%s hint = %q", test.word, output.String())
		}
	}
	if code := runDNS([]string{"example.test"}, "test"); code != 2 {
		t.Errorf("exit = %d", code)
	}
}

func TestDNSAddressesAreColored(t *testing.T) {
	cyan := func(text string) string { return richPaint(text, richCyan, false) }
	result := Result{
		Probe: "dns.lookup", Status: StatusPass, Summary: "192.0.2.10 → 192.0.2.10, 2001:db8::10 · DNS server 192.0.2.10",
		Metrics: map[string]interface{}{"addresses": []interface{}{"192.0.2.10", "2001:db8::10"}},
	}
	want := "192.0.2.10 → " + cyan("192.0.2.10") + ", " + cyan("2001:db8::10") + " · DNS server 192.0.2.10"
	if line := formatResultLine(result, true); !strings.Contains(line, want) {
		t.Errorf("colored line = %q", line)
	}
	if line := formatResultLine(result, false); strings.Contains(line, "\033") {
		t.Errorf("plain line = %q", line)
	}
	rows := dnsOutputRows()
	rows[1].CNAME = "alias.test."
	table := strings.Join(dnsAnswerLines(rows, 0, true), "\n")
	for _, address := range []string{"192.0.2.10", "192.0.2.11", "2001:db8::10", "2001:db8::11"} {
		if !strings.Contains(table, cyan(address)) {
			t.Errorf("%s is not colored: %q", address, table)
		}
	}
	for _, text := range []string{"1.1.1.1", "alias.test.", T("observe.dns_compare.none")} {
		if strings.Contains(table, cyan(text)) {
			t.Errorf("%s is colored as an answer: %q", text, table)
		}
	}
}

func TestDNSLookupShowsAddressesWhenLineIsCut(t *testing.T) {
	rows := dnsOutputRows()[1:]
	result := Result{
		Probe: "dns.lookup", Status: StatusPass, Summary: "example.test → 192.0.2.10, 192.0.2.11, 2001:db8::10, 2001:db8::11",
		Metrics:  map[string]interface{}{"answers": rows},
		Evidence: []Evidence{{Label: "answers", Value: dnsCompareTable(rows)}},
	}
	for _, whole := range []bool{true, false} {
		var output strings.Builder
		printProbeEnd(&output, result, whole, false)
		if shown := strings.Contains(ansi.Strip(output.String()), "2001:db8::11"); shown == whole {
			t.Errorf("whole = %v, address table shown = %v:\n%s", whole, shown, output.String())
		}
	}
}
