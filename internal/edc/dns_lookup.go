package edc

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	resolvConfPath = "/etc/resolv.conf"
	// dnsDirectBudget은 DNS 서버가 답하지 않을 때 이미 받은 시스템 답을 붙잡아 두는 최대 시간이다.
	dnsDirectBudget = 3 * time.Second
	dnsServerBudget = time.Second
	// 시스템 답에 IPv6만 있으면 이름은 있다는 뜻이라, IPv4가 없다는 답을 한 번 더 확인한다.
	dnsContradictionRounds = 2
)

// dnsIPv6Budget은 IPv4를 아는데 IPv6만 더 찾을 때의 한도다. IPv6가 원래 없는 이름이 많아 응답 없는 서버를 오래 기다리지 않는다.
// 느린 CI에서 시험이 흔들리지 않게 시험이 늘릴 수 있다.
var dnsIPv6Budget = 200 * time.Millisecond

func init() {
	warnEvidenceProbes["dns.lookup"] = true
	cutEvidenceProbes["dns.lookup"] = true
}

func runDNSLookup(args []string, version string) int {
	var resolvers resolverFlags
	flags := probeFlags{
		prompt: T("cli.prompt.host"),
		bind:   func(set *flag.FlagSet) { set.Var(&resolvers, "resolver", T("command.dns.option.resolver")) },
		check: func() error {
			if len(resolvers) > 1 {
				return errors.New(T("observe.dns_lookup.one_resolver"))
			}
			return nil
		},
	}
	return runTargetProbeWithFlags(args, version, "dns lookup", "dns.lookup", flags, func(ctx context.Context, host string) Result {
		if len(resolvers) == 1 {
			return probeDNSServer(ctx, host, resolvers[0])
		}
		return probeDNS(ctx, host)
	})
}

func probeDNS(ctx context.Context, host string) Result {
	result := probeDNSWith(ctx, host, systemDNSRow, configuredDNSServers)
	if result.Status != StatusFail {
		// 저장된 report와 비교할 수 있게 cname은 정규화하지 않은 값으로 남긴다.
		result.Metrics["cname"], _ = net.DefaultResolver.LookupCNAME(ctx, host)
	}
	return result
}

// probeDNSWith는 시스템 답에 주소가 빠졌을 때만 servers를 부른다. DNS 설정을 읽는 명령이 멈춰도 시스템 조회의 시간을 쓰지 않는다.
func probeDNSWith(ctx context.Context, host string, lookupSystem func(context.Context, string) dnsCompareRow, servers func(context.Context) []string) Result {
	started := time.Now()
	system := lookupSystem(ctx, host)
	rows := []dnsCompareRow{system}
	ipv4, ipv6 := system.IPv4, system.IPv6
	var notes []string
	var sources []string
	if (len(ipv4) == 0 || len(ipv6) == 0) && dnsServerKnowsName(host) {
		rounds := 1
		if len(ipv4) == 0 && len(ipv6) > 0 {
			rounds = dnsContradictionRounds
		}
		for _, row := range askDNSServers(ctx, host, servers, len(ipv4) == 0, len(ipv6) == 0, rounds) {
			rows = append(rows, row)
			if len(ipv4) == 0 && len(row.IPv4) > 0 {
				ipv4 = row.IPv4
				notes = append(notes, T("observe.dns_lookup.missing", "IPv4", row.Resolver))
				sources = append(sources, row.Resolver)
			}
			if len(ipv6) == 0 && len(row.IPv6) > 0 {
				ipv6 = row.IPv6
				notes = append(notes, T("observe.dns_lookup.missing", "IPv6", row.Resolver))
				sources = append(sources, row.Resolver)
			}
		}
	}
	addresses := joinDNSAddresses(ipv4, ipv6)
	metrics := map[string]interface{}{
		"name": host, "addresses": addresses, "cname": system.CNAME,
		"system_addresses": joinDNSAddresses(system.IPv4, system.IPv6), "answers": rows,
	}
	evidence := []Evidence{{Label: T("observe.dns_compare.details"), Value: dnsCompareTable(rows)}}
	if system.Status != "ok" {
		result := resultFromError("dns.lookup", started, "dns", errors.New(system.Error))
		if len(addresses) > 0 {
			result.Summary = T("observe.dns_lookup.system_failed", system.Error, strings.Join(slices.Compact(sources), ", "), strings.Join(addresses, ", "))
			result.Metrics, result.Evidence = metrics, evidence
		}
		return result
	}
	// IPv6 연결이 없는 host의 시스템 resolver는 AAAA를 묻지 않기도 한다. 정상이므로 IPv4가 빠졌을 때만 WARN이다.
	status := StatusPass
	if len(system.IPv4) == 0 && len(ipv4) > 0 {
		status = StatusWarn
	}
	summary := fmt.Sprintf("%s → %s", host, strings.Join(addresses, ", "))
	if len(notes) > 0 {
		summary += " · " + strings.Join(notes, " · ")
	}
	return Result{
		Probe: "dns.lookup", Status: status, StartedAt: started.UTC(), DurationMS: time.Since(started).Milliseconds(),
		Summary: summary, Metrics: metrics, Evidence: evidence,
	}
}

func probeDNSServer(ctx context.Context, host, server string) Result {
	started := time.Now()
	row := directDNSRow(ctx, host, server)
	addresses := joinDNSAddresses(row.IPv4, row.IPv6)
	if row.Status != "ok" && len(addresses) == 0 {
		return resultFromError("dns.lookup", started, "dns", errors.New(T("observe.dns_lookup.server_failed", server, host, row.Error)))
	}
	if len(addresses) == 0 {
		return resultFromError("dns.lookup", started, "dns", errors.New(T("observe.dns_lookup.server_empty", server, host)))
	}
	return Result{
		Probe: "dns.lookup", Status: StatusPass, StartedAt: started.UTC(), DurationMS: time.Since(started).Milliseconds(),
		Summary:  fmt.Sprintf("%s → %s · %s", host, strings.Join(addresses, ", "), T("observe.dns_lookup.server", server)),
		Metrics:  map[string]interface{}{"name": host, "addresses": addresses, "cname": row.CNAME, "resolver": server, "answers": []dnsCompareRow{row}},
		Evidence: []Evidence{{Label: T("observe.dns_compare.details"), Value: dnsCompareTable([]dnsCompareRow{row})}},
	}
}

func configuredDNSServers(ctx context.Context) []string {
	if runtime.GOOS == "darwin" {
		// commandOutput은 출력을 진행 줄에 내보낸다. 이 설정은 조회의 진행 상황이 아니므로 직접 실행한다.
		if output, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--dns").Output(); err == nil {
			if servers := parseScutilNameservers(string(output)); len(servers) > 0 {
				return servers
			}
		}
	}
	data, err := os.ReadFile(resolvConfPath)
	if err != nil {
		return nil
	}
	return parseResolvConf(string(data)).Nameservers
}

// parseScutilNameservers는 모든 이름을 받는 resolver의 서버만 읽는다. domain이 있는 resolver는 그 영역의 이름만 받고,
// scoped resolver는 특정 interface에 묶인 요청만 받는다.
func parseScutilNameservers(output string) []string {
	output, _, _ = strings.Cut(output, "DNS configuration (for scoped queries)")
	var servers []string
	for _, block := range strings.Split(output, "resolver #")[1:] {
		var found []string
		scoped := false
		for _, line := range strings.Split(block, "\n") {
			key, value, ok := strings.Cut(line, " : ")
			key, value = strings.TrimSpace(key), strings.TrimSpace(value)
			switch {
			case !ok:
			case key == "domain":
				scoped = true
			case strings.HasPrefix(key, "nameserver["):
				found = append(found, value)
			}
		}
		for _, server := range found {
			if !scoped && !slices.Contains(servers, server) {
				servers = append(servers, server)
			}
		}
	}
	return servers
}

// dnsServerKnowsName은 DNS 서버에 그대로 물어도 되는 이름인지다. 점이 없는 이름은 search domain이나 hosts 파일이,
// .local은 mDNS가 풀기 때문에 DNS 서버의 답이 시스템 답과 다른 대상을 가리킬 수 있다.
func dnsServerKnowsName(host string) bool {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	return net.ParseIP(name) == nil && !strings.Contains(name, ":") && strings.Contains(name, ".") && !strings.HasSuffix(name, ".local")
}

// askDNSServers는 물은 서버의 답을 순서대로 돌려준다. 빠진 주소를 모두 얻으면 멈춘다. IPv4가 이미 있으면
// 이름이 없다고 답한 서버에서도 멈춘다. 그 이름은 hosts 파일이나 사내 영역에만 있을 수 있다.
// 새로 만든 레코드는 같은 DNS 서버라도 낡은 부정 캐시 때문에 있다와 없다를 번갈아 답할 수 있어 rounds만큼 다시 묻는다.
// servers가 걸리는 시간도 dnsDirectBudget에 넣는다.
func askDNSServers(ctx context.Context, host string, servers func(context.Context) []string, needIPv4, needIPv6 bool, rounds int) []dnsCompareRow {
	ctx, cancel := context.WithTimeout(ctx, dnsDirectBudget)
	defer cancel()
	var rows []dnsCompareRow
	shortened := false
	addresses := servers(ctx)
	for range rounds {
		for _, server := range addresses {
			if ctx.Err() != nil {
				return rows
			}
			serverContext, cancelServer := context.WithTimeout(ctx, dnsServerBudget)
			row := directDNSRow(serverContext, host, server)
			cancelServer()
			rows = append(rows, row)
			needIPv4 = needIPv4 && len(row.IPv4) == 0
			needIPv6 = needIPv6 && len(row.IPv6) == 0
			if !needIPv4 && (!needIPv6 || row.Status == "NXDOMAIN") {
				return rows
			}
			if !needIPv4 && row.Status == "ok" && !shortened {
				shortened = true
				ctx, cancel = context.WithTimeout(ctx, dnsIPv6Budget)
				defer cancel()
			}
		}
	}
	return rows
}

func joinDNSAddresses(ipv4, ipv6 []string) []string {
	addresses := append(append([]string{}, ipv4...), ipv6...)
	sort.Strings(addresses)
	return addresses
}
