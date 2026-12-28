package edc

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func startLookupDNS(t *testing.T, rcode int, records ...string) (string, *atomic.Int32) {
	t.Helper()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	queries := new(atomic.Int32)
	server := &dns.Server{PacketConn: packet, Handler: dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		queries.Add(1)
		response := new(dns.Msg)
		response.SetRcode(request, rcode)
		for _, text := range records {
			record, err := dns.NewRR(text)
			if err != nil {
				t.Error(err)
				continue
			}
			if record.Header().Rrtype == request.Question[0].Qtype {
				response.Answer = append(response.Answer, record)
			}
		}
		_ = writer.WriteMsg(response)
	})}
	go server.ActivateAndServe()
	t.Cleanup(func() { _ = server.Shutdown() })
	return packet.LocalAddr().String(), queries
}

func fixedSystemDNS(row dnsCompareRow) func(context.Context, string) dnsCompareRow {
	row.Resolver = "system"
	return func(context.Context, string) dnsCompareRow { return row }
}

func fixedDNSServers(servers ...string) func(context.Context) []string {
	return func(context.Context) []string { return servers }
}

const (
	lookupA    = "example.test. 60 IN A 192.0.2.10"
	lookupAAAA = "example.test. 60 IN AAAA 2001:db8::10"
)

func TestDNSLookupAddsFamilyMissingFromSystem(t *testing.T) {
	server, _ := startLookupDNS(t, dns.RcodeSuccess, lookupA, lookupAAAA)
	for _, test := range []struct {
		name   string
		system dnsCompareRow
		status Status
	}{
		{"IPv4", dnsCompareRow{Status: "ok", IPv6: []string{"2001:db8::10"}}, StatusWarn},
		{"IPv6", dnsCompareRow{Status: "ok", IPv4: []string{"192.0.2.10"}}, StatusPass},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := probeDNSWith(context.Background(), "example.test", fixedSystemDNS(test.system), fixedDNSServers(server))
			if result.Status != test.status || !slices.Equal(result.Metrics["addresses"].([]string), []string{"192.0.2.10", "2001:db8::10"}) {
				t.Fatalf("result = %+v", result)
			}
			if system := result.Metrics["system_addresses"].([]string); len(system) != 1 {
				t.Fatalf("system addresses = %v", system)
			}
			for _, want := range []string{"192.0.2.10", "2001:db8::10", T("observe.dns_lookup.missing", test.name, server)} {
				if !strings.Contains(result.Summary, want) {
					t.Errorf("summary %q lacks %q", result.Summary, want)
				}
			}
		})
	}
}

func TestDNSLookupKeepsSystemAnswer(t *testing.T) {
	answering, answeringQueries := startLookupDNS(t, dns.RcodeSuccess, lookupA, lookupAAAA)
	missing, _ := startLookupDNS(t, dns.RcodeNameError)
	refusing, _ := startLookupDNS(t, dns.RcodeRefused)
	ipv4 := dnsCompareRow{Status: "ok", IPv4: []string{"198.51.100.7"}}
	both := dnsCompareRow{Status: "ok", IPv4: []string{"198.51.100.7"}, IPv6: []string{"2001:db8::7"}}
	for _, test := range []struct {
		name, host string
		system     dnsCompareRow
		servers    []string
	}{
		{"complete answer with other addresses", "example.test", both, []string{answering}},
		{"short name", "intranet", ipv4, []string{answering}},
		{"localhost", "localhost", ipv4, []string{answering}},
		{"mDNS", "printer.local", ipv4, []string{answering}},
		{"IPv4 literal", "198.51.100.7", ipv4, []string{answering}},
		{"IPv6 literal with zone", "fe80::1%en0.5", ipv4, []string{answering}},
		{"unknown to the DNS server", "example.test", ipv4, []string{missing}},
		{"refused", "example.test", ipv4, []string{refusing}},
		{"no DNS server", "example.test", ipv4, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := probeDNSWith(context.Background(), test.host, fixedSystemDNS(test.system), fixedDNSServers(test.servers...))
			if result.Status != StatusPass || !slices.Equal(result.Metrics["addresses"].([]string), joinDNSAddresses(test.system.IPv4, test.system.IPv6)) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
	if count := answeringQueries.Load(); count != 0 {
		t.Fatalf("DNS server got %d queries", count)
	}
}

func TestDNSLookupNamesSourceWhenServerAnswersDifferently(t *testing.T) {
	server, _ := startLookupDNS(t, dns.RcodeSuccess, lookupA, lookupAAAA)
	result := probeDNSWith(context.Background(), "example.test", fixedSystemDNS(dnsCompareRow{Status: "ok", IPv4: []string{"198.51.100.7"}}), fixedDNSServers(server))
	if result.Status != StatusPass || !slices.Equal(result.Metrics["addresses"].([]string), []string{"198.51.100.7", "2001:db8::10"}) ||
		!slices.Equal(result.Metrics["system_addresses"].([]string), []string{"198.51.100.7"}) || !strings.Contains(result.Summary, T("observe.dns_lookup.missing", "IPv6", server)) {
		t.Fatalf("result = %+v", result)
	}
}

func TestDNSLookupAsksAgainAfterStaleNXDOMAIN(t *testing.T) {
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var queries atomic.Int32
	server := &dns.Server{PacketConn: packet, Handler: dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		if queries.Add(1) == 1 {
			response.Rcode = dns.RcodeNameError
		} else if request.Question[0].Qtype == dns.TypeA {
			record, _ := dns.NewRR(lookupA)
			response.Answer = append(response.Answer, record)
		}
		_ = writer.WriteMsg(response)
	})}
	go server.ActivateAndServe()
	t.Cleanup(func() { _ = server.Shutdown() })
	result := probeDNSWith(context.Background(), "example.test", fixedSystemDNS(dnsCompareRow{Status: "ok", IPv6: []string{"2001:db8::10"}}), fixedDNSServers(packet.LocalAddr().String()))
	if result.Status != StatusWarn || !slices.Contains(result.Metrics["addresses"].([]string), "192.0.2.10") {
		t.Fatalf("result = %+v", result)
	}
}

func TestParseScutilNameserversSkipsDomainAndScopedResolvers(t *testing.T) {
	output := `DNS configuration

resolver #1
  search domain[0] : tail.example
  nameserver[0] : 100.100.100.100
  nameserver[1] : fd7a:115c:a1e0::53

resolver #2
  nameserver[0] : 192.0.2.1
  nameserver[1] : 100.100.100.100

resolver #3
  domain   : corp.example
  nameserver[0] : 192.0.2.53

DNS configuration (for scoped queries)

resolver #1
  nameserver[0] : 192.0.2.99
`
	if servers := parseScutilNameservers(output); !slices.Equal(servers, []string{"100.100.100.100", "fd7a:115c:a1e0::53", "192.0.2.1"}) {
		t.Fatalf("servers = %v", servers)
	}
}

func TestDNSLookupTriesNextServer(t *testing.T) {
	refusing, _ := startLookupDNS(t, dns.RcodeNameError)
	answering, _ := startLookupDNS(t, dns.RcodeSuccess, lookupA)
	result := probeDNSWith(context.Background(), "example.test", fixedSystemDNS(dnsCompareRow{Status: "ok", IPv6: []string{"2001:db8::10"}}), fixedDNSServers(refusing, answering))
	if result.Status != StatusWarn || !strings.Contains(result.Summary, answering) {
		t.Fatalf("result = %+v", result)
	}
}

func TestDNSLookupSystemFailureStaysFail(t *testing.T) {
	server, _ := startLookupDNS(t, dns.RcodeSuccess, lookupA)
	failed := fixedSystemDNS(dnsCompareRow{Status: "NXDOMAIN", Error: "no such host"})
	result := probeDNSWith(context.Background(), "example.test", failed, fixedDNSServers(server))
	if result.Status != StatusFail || result.Error == nil || !strings.Contains(result.Summary, "192.0.2.10") || !strings.Contains(result.Summary, "no such host") {
		t.Fatalf("result = %+v", result)
	}
	if result = probeDNSWith(context.Background(), "example.test", failed, fixedDNSServers()); result.Status != StatusFail || result.Summary != "no such host" {
		t.Fatalf("result without server = %+v", result)
	}
}

func TestDNSLookupResolverAsksOnlyThatServer(t *testing.T) {
	server, queries := startLookupDNS(t, dns.RcodeSuccess, lookupA, lookupAAAA)
	path := filepath.Join(t.TempDir(), "report.json")
	if code := runDNS([]string{"lookup", "example.test", "--resolver", server, "--json", path}, "test"); code != 0 || queries.Load() != 2 {
		t.Fatalf("exit = %d, queries = %d", code, queries.Load())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var report Report
	if err := json.Unmarshal(data, &report); err != nil || report.Results[0].Metrics["resolver"] != server || len(report.Results[0].Metrics["addresses"].([]interface{})) != 2 {
		t.Fatalf("report = %s, error = %v", data, err)
	}
	if code := runDNS([]string{"lookup", "--resolver", server, "--resolver", server, "example.test"}, "test"); code != 2 {
		t.Fatalf("two resolvers exit = %d", code)
	}
	empty, _ := startLookupDNS(t, dns.RcodeSuccess)
	missing, _ := startLookupDNS(t, dns.RcodeNameError)
	for _, failing := range []string{empty, missing} {
		if result := probeDNSServer(context.Background(), "example.test", failing); result.Status != StatusFail || result.Error == nil {
			t.Fatalf("result = %+v", result)
		}
	}
}

func TestDNSLookupRedactsAddresses(t *testing.T) {
	server, _ := startLookupDNS(t, dns.RcodeSuccess, lookupA)
	result := probeDNSWith(context.Background(), "example.test", fixedSystemDNS(dnsCompareRow{Status: "ok", IPv6: []string{"2001:db8::10"}}), fixedDNSServers(server))
	data, err := json.Marshal(buildReport("test", time.Now(), nil, []Result{result}, true))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"192.0.2.10", "2001:db8::10", "127.0.0.1"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("redacted report has %s: %s", secret, data)
		}
	}
}

func TestAllIPsAcceptsDNSWarning(t *testing.T) {
	dnsResult := Result{Status: StatusWarn, Metrics: map[string]interface{}{"system_addresses": []string{}, "addresses": []string{"192.0.2.10"}}}
	if result := probeAllIPs(context.Background(), dnsResult, "example.test", "443", "https://example.test"); result.Summary != T("observe.probe.endpoints_empty") {
		t.Fatalf("result = %+v", result)
	}
}

// DNS 설정을 읽는 명령이 멈춰도 시스템 조회는 제시간에 끝나고, 이미 받은 시스템 답은 dnsDirectBudget 안에 나온다.
func TestDNSLookupReadsDNSSettingsOnlyForAMissingAddress(t *testing.T) {
	for _, test := range []struct {
		name   string
		system dnsCompareRow
		reads  int
	}{
		{"complete", dnsCompareRow{Status: "ok", IPv4: []string{"198.51.100.7"}, IPv6: []string{"2001:db8::7"}}, 0},
		{"IPv4 missing", dnsCompareRow{Status: "ok", IPv6: []string{"2001:db8::7"}}, 1},
		{"IPv6 missing", dnsCompareRow{Status: "ok", IPv4: []string{"198.51.100.7"}}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			reads := 0
			hanging := func(ctx context.Context) []string {
				reads++
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > dnsDirectBudget {
					t.Errorf("the settings can take until %v", deadline)
				}
				return nil
			}
			system := func(_ context.Context, _ string) dnsCompareRow {
				if reads != 0 {
					t.Error("the settings were read before the system lookup")
				}
				return test.system
			}
			result := probeDNSWith(ctx, "example.test", system, hanging)
			if result.Status != StatusPass || reads != test.reads || !slices.Equal(result.Metrics["addresses"].([]string), joinDNSAddresses(test.system.IPv4, test.system.IPv6)) {
				t.Fatalf("%d reads, result = %+v", reads, result)
			}
		})
	}
}

// 첫 서버에 IPv6가 없어도 다음 서버의 IPv6를 더한다. 이미 채운 주소는 뒤 서버의 답으로 바꾸지 않는다.
func TestDNSLookupTriesNextServerForIPv6(t *testing.T) {
	budget := dnsIPv6Budget
	dnsIPv6Budget = dnsDirectBudget
	t.Cleanup(func() { dnsIPv6Budget = budget })
	onlyIPv4, _ := startLookupDNS(t, dns.RcodeSuccess, lookupA)
	other, _ := startLookupDNS(t, dns.RcodeSuccess, "example.test. 60 IN A 198.51.100.9", lookupAAAA)
	last, lastQueries := startLookupDNS(t, dns.RcodeSuccess, lookupA, lookupAAAA)
	for _, test := range []struct {
		name   string
		system dnsCompareRow
		status Status
	}{
		{"IPv6 missing", dnsCompareRow{Status: "ok", IPv4: []string{"192.0.2.10"}}, StatusPass},
		{"both missing", dnsCompareRow{Status: "NXDOMAIN", Error: "no such host"}, StatusFail},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := probeDNSWith(context.Background(), "example.test", fixedSystemDNS(test.system), fixedDNSServers(onlyIPv4, other, last))
			if result.Status != test.status || !slices.Equal(result.Metrics["addresses"].([]string), []string{"192.0.2.10", "2001:db8::10"}) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
	if count := lastQueries.Load(); count != 0 {
		t.Fatalf("a server after the complete answer got %d queries", count)
	}
}

// IPv4를 알면 응답 없는 서버를 dnsIPv6Budget까지만 기다리고 다음 서버에 묻는다. 첫 서버가 응답하지 않아도 같다.
func TestDNSLookupWaitsShortlyForMissingIPv6(t *testing.T) {
	budget := dnsIPv6Budget
	dnsIPv6Budget = 50 * time.Millisecond
	t.Cleanup(func() { dnsIPv6Budget = budget })
	onlyIPv4, queries := startLookupDNS(t, dns.RcodeSuccess, lookupA)
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	address := silent.LocalAddr().String()
	started := time.Now()
	result := probeDNSWith(context.Background(), "example.test", fixedSystemDNS(dnsCompareRow{Status: "ok", IPv4: []string{"192.0.2.10"}}), fixedDNSServers(address, onlyIPv4, address))
	if elapsed := time.Since(started); elapsed >= dnsServerBudget {
		t.Errorf("the lookup took %s", elapsed)
	}
	if queries.Load() == 0 {
		t.Error("the server after the silent one got no query")
	}
	if result.Status != StatusPass || !slices.Equal(result.Metrics["addresses"].([]string), []string{"192.0.2.10"}) {
		t.Fatalf("result = %+v", result)
	}
}
