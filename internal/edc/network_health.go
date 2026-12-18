package edc

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

type networkReading struct {
	Status string  `json:"status"`
	Value  *uint64 `json:"value,omitempty"`
	Text   string  `json:"text,omitempty"`
	Reason string  `json:"reason,omitempty"`
}

type networkHealth struct {
	Supported bool                      `json:"supported"`
	Scope     string                    `json:"scope"`
	Settings  map[string]networkReading `json:"settings,omitempty"`
	Gauges    map[string]networkReading `json:"gauges,omitempty"`
	Counters  map[string]networkReading `json:"counters,omitempty"`
	// NICInterfaces는 interface마다 읽은 장치 쪽 drop이다. Counters의 nic_* 값은 이를 모두 더한 값이고, top --interface는
	// 고른 interface만 다시 더한다.
	NICInterfaces map[string]map[string]networkReading `json:"-"`
}

type networkCounterRate struct {
	Status    string   `json:"status"`
	PerSecond *float64 `json:"per_s,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

type networkHealthRate struct {
	networkHealth
	Rates map[string]networkCounterRate `json:"rates,omitempty"`
}

func networkNumber(value uint64) networkReading {
	return networkReading{Status: "observed", Value: &value}
}

func networkUnavailable(reason string) networkReading {
	return networkReading{Status: "unavailable", Reason: reason}
}

// sumNetworkNICCounters는 keep에 맞는 interface의 장치 쪽 drop을 counter마다 더한다. 더할 interface 하나라도 읽지 못했으면
// 합은 그 interface의 unavailable이고, 맞는 interface가 없으면 no interface다.
func sumNetworkNICCounters(perInterface map[string]map[string]networkReading, keep func(string) bool) map[string]networkReading {
	type sum struct {
		total   uint64
		counted int
		failure *networkReading
	}
	sums := map[string]*sum{}
	for iface, counters := range perInterface {
		for name, reading := range counters {
			if sums[name] == nil {
				sums[name] = &sum{}
			}
			if !keep(iface) {
				continue
			}
			if reading.Value == nil {
				sums[name].failure = &reading
				continue
			}
			sums[name].total += *reading.Value
			sums[name].counted++
		}
	}
	result := make(map[string]networkReading, len(sums))
	for name, value := range sums {
		switch {
		case value.failure != nil:
			result[name] = *value.failure
		case value.counted == 0:
			result[name] = networkUnavailable("no interface")
		default:
			result[name] = networkNumber(value.total)
		}
	}
	return result
}

func networkReadingText(value networkReading) string {
	if value.Value != nil {
		return fmt.Sprint(*value.Value)
	}
	if value.Text != "" {
		return value.Text
	}
	if value.Status == "" {
		return "unavailable"
	}
	return value.Status
}

func calculateNetworkHealthRate(previous, current *networkHealth, seconds float64) *networkHealthRate {
	if current == nil {
		return nil
	}
	result := &networkHealthRate{networkHealth: *current, Rates: make(map[string]networkCounterRate)}
	// 대시보드는 rate를 수백 행 보관한다. interface마다의 값은 snapshot에서만 쓰므로 rate에 남기지 않는다.
	result.NICInterfaces = nil
	for name, now := range current.Counters {
		rate := networkCounterRate{Status: "unavailable", Reason: "two consecutive observations required"}
		if now.Value == nil {
			rate.Reason = now.Reason
		} else if previous != nil && previous.Scope == current.Scope {
			before := previous.Counters[name]
			if before.Value != nil && seconds > 0 {
				if *now.Value >= *before.Value {
					value := float64(*now.Value-*before.Value) / seconds
					rate.Status, rate.PerSecond, rate.Reason = "observed", &value, ""
				} else {
					rate.Reason = "counter reset"
				}
			}
		}
		result.Rates[name] = rate
	}
	return result
}

// networkTCPMemoryUsage는 TCP가 쓰는 page를 tcp_mem의 상한(세 번째 값)과 비교한다. 상한에 닿으면 커널이 새 버퍼를 거부하고
// 연결을 끊는다. 두 번째 값(pressure)부터는 버퍼를 줄이기 시작한다.
func networkTCPMemoryUsage(health *networkHealth) (float64, bool) {
	if health == nil {
		return 0, false
	}
	pages := health.Gauges["tcp_memory_pages"].Value
	fields := strings.Fields(health.Settings["net.ipv4.tcp_mem"].Text)
	if pages == nil || len(fields) != 3 {
		return 0, false
	}
	limit, ok := parseNetworkUint(fields[2], 10)
	if !ok || limit == 0 {
		return 0, false
	}
	return float64(*pages) / float64(limit) * 100, true
}

func networkTCPMemoryText(health *networkHealth) string {
	if health == nil {
		return "—"
	}
	limit := "—"
	if fields := strings.Fields(health.Settings["net.ipv4.tcp_mem"].Text); len(fields) == 3 {
		limit = fields[2]
	}
	text := networkReadingText(health.Gauges["tcp_memory_pages"]) + "/" + limit + " pages"
	if usage, ok := networkTCPMemoryUsage(health); ok {
		text += fmt.Sprintf(" (%.1f%%)", usage)
	}
	return text
}

func networkConntrackUsage(health *networkHealth) (float64, bool) {
	if health == nil {
		return 0, false
	}
	count, limit := health.Gauges["conntrack_entries"].Value, health.Settings["net.netfilter.nf_conntrack_max"].Value
	if count == nil || limit == nil || *limit == 0 {
		return 0, false
	}
	return float64(*count) / float64(*limit) * 100, true
}

func printInfoNetworkHealth(writer io.Writer, health *networkHealth, color, verbose bool) {
	if (health == nil || !health.Supported) && !verbose {
		return
	}
	style := newInfoStyle(color)
	fmt.Fprintln(writer)
	style.line(writer, style.heading("Network Limits"))
	if health == nil || !health.Supported {
		style.tree(writer, "└──", style.dim("Unsupported: Linux network limits require Linux"))
		return
	}
	ct := networkReadingText(health.Gauges["conntrack_entries"]) + " / " + networkReadingText(health.Settings["net.netfilter.nf_conntrack_max"])
	if usage, ok := networkConntrackUsage(health); ok {
		// edc top의 conntrack 칸과 같은 기준이다.
		ct += " " + style.level(fmt.Sprintf("(%.1f%%)", usage), topThreshold{warn: 90, danger: 98}.level(usage))
	}
	setting := func(name string) string { return networkReadingText(health.Settings[name]) }
	entry := func(label string, parts ...string) string { return style.kv(label, style.join(" · ", parts...)) }
	lines := []string{
		entry("Conntrack", ct),
		entry("TCP memory", networkTCPMemoryText(health), "orphans="+networkReadingText(health.Gauges["tcp_orphans"])),
		entry("Local ports", setting("net.ipv4.ip_local_port_range"), style.kv("Reserved", setting("net.ipv4.ip_local_reserved_ports"))),
		entry("Listen", "accept="+setting("net.core.somaxconn"), "SYN="+setting("net.ipv4.tcp_max_syn_backlog"), "syncookies="+setting("net.ipv4.tcp_syncookies")),
		entry("Socket buffer max", "receive="+setting("net.core.rmem_max"), "send="+setting("net.core.wmem_max")+" bytes"),
		entry("Receive backlog", setting("net.core.netdev_max_backlog"), "budget="+setting("net.core.netdev_budget"), "budget_us="+setting("net.core.netdev_budget_usecs")),
		entry("Neighbor max", "IPv4="+setting("net.ipv4.neigh.default.gc_thresh3"), "IPv6="+setting("net.ipv6.neigh.default.gc_thresh3")),
		entry("Routing", "forward(v4/v6)="+setting("net.ipv4.ip_forward")+"/"+setting("net.ipv6.conf.all.forwarding"), "rp_filter(all/default)="+setting("net.ipv4.conf.all.rp_filter")+"/"+setting("net.ipv4.conf.default.rp_filter")),
	}
	var drops []string
	if verbose {
		gauge := func(name string) string { return networkReadingText(health.Gauges[name]) }
		lines = append(lines, entry("TCP sockets", "in use="+gauge("tcp_inuse"), "established="+gauge("tcp_established"), "TIME_WAIT="+gauge("tcp_time_wait")))
		drops = networkDropLines(style.textStyle, health)
		if len(drops) == 0 {
			lines = append(lines, style.kv("Drops since boot", style.good("none")))
		} else {
			lines = append(lines, style.dim("Drops since boot (edc check shows whether they still grow)"))
		}
	}
	for index, line := range lines {
		branch, indent := "├──", "│   "
		if index == len(lines)-1 {
			branch, indent = "└──", "    "
		}
		style.tree(writer, branch, line)
		if index == len(lines)-1 {
			for _, drop := range drops {
				style.write(writer, indent, indent, drop)
			}
		}
	}
	if verbose {
		style.line(writer, style.dim(fmt.Sprintf("    Scope: %s; softnet and TCP TIME_WAIT can be host-wide.", health.Scope)))
		for _, name := range networkSettingNames {
			reading := health.Settings[name]
			line := "    " + style.kv(name, networkReadingText(reading))
			if reading.Reason != "" {
				line += style.dim(" (" + infoSingleLine(reading.Reason) + ")")
			}
			style.line(writer, line)
		}
	}
}

// networkDropLabels는 info에 적는 drop과 오류 카운터의 순서와 이름이다. 모두 부팅 뒤 늘어나기만 한다.
var networkDropLabels = []struct{ name, label string }{
	{"listen_overflows", "listen overflows"}, {"listen_drops", "listen drops"}, {"syn_cookies_sent", "SYN cookies sent"},
	{"conntrack_drop", "conntrack drops"}, {"conntrack_early_drop", "conntrack early drops"}, {"conntrack_insert_failed", "conntrack insert failures"},
	{"udp_rcvbuf_errors", "UDP receive buffer errors"}, {"udp_sndbuf_errors", "UDP send buffer errors"},
	{"softnet_dropped", "softnet drops"}, {"softnet_time_squeeze", "softnet budget exhausted"},
	{"tcp_memory_pressures", "TCP memory pressure"}, {"tcp_abort_on_memory", "TCP aborts on memory"}, {"tcp_rcv_pruned", "TCP receive queue pruned"},
	{"nic_rx_missed", "NIC rx missed"}, {"nic_rx_fifo", "NIC rx FIFO errors"}, {"nic_tx_fifo", "NIC tx FIFO errors"},
}

// networkDropLines는 0이 아닌 drop 카운터다. 한 번 읽은 누적값이라 지금 늘고 있는지는 알 수 없어 경고색만 쓴다.
func networkDropLines(style textStyle, health *networkHealth) []string {
	var lines []string
	for _, drop := range networkDropLabels {
		if value := health.Counters[drop.name].Value; value != nil && *value > 0 {
			lines = append(lines, style.warn(fmt.Sprintf("%-28s %d", drop.label, *value)))
		}
	}
	return lines
}

var networkSettingNames = []string{
	"net.netfilter.nf_conntrack_max",
	"net.ipv4.ip_local_port_range", "net.ipv4.ip_local_reserved_ports",
	"net.core.somaxconn", "net.ipv4.tcp_max_syn_backlog", "net.ipv4.tcp_syncookies",
	"net.core.rmem_max", "net.core.wmem_max", "net.ipv4.tcp_rmem", "net.ipv4.tcp_wmem", "net.ipv4.tcp_mem",
	"net.core.netdev_max_backlog", "net.core.netdev_budget", "net.core.netdev_budget_usecs",
	"net.ipv4.neigh.default.gc_thresh3", "net.ipv6.neigh.default.gc_thresh3",
	"net.ipv4.conf.all.rp_filter", "net.ipv4.conf.default.rp_filter",
	"net.ipv4.ip_forward", "net.ipv6.conf.all.forwarding",
}

func networkRateText(health *networkHealthRate, name string) string {
	if health == nil || health.Rates[name].PerSecond == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f", *health.Rates[name].PerSecond)
}

func networkGaugeText(health *networkHealthRate, name string) string {
	if health == nil || health.Gauges[name].Value == nil {
		return "—"
	}
	return fmt.Sprint(*health.Gauges[name].Value)
}

func networkHealthLines(health *networkHealthRate) []string {
	if health == nil || !health.Supported {
		return []string{"network limits · unsupported (Linux only)"}
	}
	ct := networkGaugeText(health, "conntrack_entries") + "/" + networkReadingText(health.Settings["net.netfilter.nf_conntrack_max"])
	if usage, ok := networkConntrackUsage(&health.networkHealth); ok {
		ct += fmt.Sprintf(" (%.1f%%)", usage)
	}
	return []string{
		"netns · conntrack " + ct + " · TCP ESTAB/CLOSE_WAIT " + networkGaugeText(health, "tcp_established"),
		"TCPv4 in-use " + networkGaugeText(health, "tcp_inuse") + " · TIME_WAIT " + networkGaugeText(health, "tcp_time_wait") + " (can be host-wide)",
		"listen/s · overflow " + networkRateText(health, "listen_overflows") + " · drop " + networkRateText(health, "listen_drops") + " · SYN cookies " + networkRateText(health, "syn_cookies_sent"),
		"drop/s · conntrack drop " + networkRateText(health, "conntrack_drop") + " · early " + networkRateText(health, "conntrack_early_drop") + " · UDP buffer " + networkRateText(health, "udp_rcvbuf_errors"),
		"softnet/s (host) · drop " + networkRateText(health, "softnet_dropped") + " · budget exhausted " + networkRateText(health, "softnet_time_squeeze"),
		"TCP mem " + networkTCPMemoryText(&health.networkHealth) + " · orphans " + networkGaugeText(health, "tcp_orphans") + " · pressure/s " + networkRateText(health, "tcp_memory_pressures") + " · abort " + networkRateText(health, "tcp_abort_on_memory"),
		"NIC/s · rx missed " + networkRateText(health, "nic_rx_missed") + " · rx fifo " + networkRateText(health, "nic_rx_fifo") + " · tx fifo " + networkRateText(health, "nic_tx_fifo") + " · rcv pruned " + networkRateText(health, "tcp_rcv_pruned"),
		"local ports " + networkReadingText(health.Settings["net.ipv4.ip_local_port_range"]) + " · accept/SYN " + networkReadingText(health.Settings["net.core.somaxconn"]) + "/" + networkReadingText(health.Settings["net.ipv4.tcp_max_syn_backlog"]),
		"— unavailable · counts are not port utilization · rates use consecutive samples",
	}
}

func parseNetworkNamedCounters(input string) map[string]uint64 {
	result := make(map[string]uint64)
	lines := strings.Split(strings.TrimSpace(input), "\n")
	for index := 0; index+1 < len(lines); index++ {
		names, values := strings.Fields(lines[index]), strings.Fields(lines[index+1])
		if len(names) < 2 || len(names) != len(values) || names[0] != values[0] {
			continue
		}
		for column := 1; column < len(names); column++ {
			if value, ok := parseNetworkUint(values[column], 10); ok {
				result[strings.TrimSuffix(names[0], ":")+"."+names[column]] = value
			}
		}
		index++
	}
	return result
}

func parseNetworkUint(value string, base int) (uint64, bool) {
	number, err := strconv.ParseUint(value, base, 64)
	return number, err == nil
}

func parseNetworkCPUStats(input string, named bool) map[string]uint64 {
	result := make(map[string]uint64)
	invalid := make(map[string]bool)
	lines := strings.Split(strings.TrimSpace(input), "\n")
	var names []string
	if named && len(lines) > 0 {
		names, lines = strings.Fields(lines[0]), lines[1:]
	}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if (named && len(fields) != len(names)) || (!named && len(fields) < 3) {
			return map[string]uint64{}
		}
		for index, field := range fields {
			name := fmt.Sprint(index)
			if named {
				name = names[index]
			}
			value, ok := parseNetworkUint(field, 16)
			if !ok || ^uint64(0)-result[name] < value {
				invalid[name] = true
				continue
			}
			result[name] += value
		}
	}
	for name := range invalid {
		delete(result, name)
	}
	return result
}

func networkSettingLines(health *networkHealthRate) []string {
	if health == nil || !health.Supported {
		return nil
	}
	setting := func(name string) string { return networkReadingText(health.Settings[name]) }
	return []string{
		"reserved ports " + setting("net.ipv4.ip_local_reserved_ports") + " · syncookies " + setting("net.ipv4.tcp_syncookies"),
		"buffer max bytes · receive " + setting("net.core.rmem_max") + " · send " + setting("net.core.wmem_max"),
		"TCP buffer min/default/max · receive " + setting("net.ipv4.tcp_rmem"),
		"TCP buffer min/default/max · send " + setting("net.ipv4.tcp_wmem"),
		"TCP memory min/pressure/max pages " + setting("net.ipv4.tcp_mem"),
		"receive backlog " + setting("net.core.netdev_max_backlog") + " · budget " + setting("net.core.netdev_budget") + " / " + setting("net.core.netdev_budget_usecs") + "us",
		"neighbor max · IPv4 " + setting("net.ipv4.neigh.default.gc_thresh3") + " · IPv6 " + setting("net.ipv6.neigh.default.gc_thresh3"),
		"forward IPv4/IPv6 " + setting("net.ipv4.ip_forward") + "/" + setting("net.ipv6.conf.all.forwarding") + " · rp_filter all/default " + setting("net.ipv4.conf.all.rp_filter") + "/" + setting("net.ipv4.conf.default.rp_filter"),
	}
}
