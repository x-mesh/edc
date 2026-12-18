package edc

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// checkCounterInterval은 drop 카운터를 두 번 읽는 간격이다. 부팅 뒤 누적된 값은 한 번 읽어서는 지금 늘고 있는지 알 수 없다.
const checkCounterInterval = time.Second

// checkCounterMargin은 두 번째로 읽은 뒤 결과를 넘기는 데 남겨 두는 시간이다. collectCheckFacts는 deadline이 지나면 늦게 온
// 원천을 버리므로, 기다리다 deadline에 걸리면 route와 DNS 판정까지 잃는다.
const checkCounterMargin = 500 * time.Millisecond

// checkDropCounters는 늘었다면 패킷이나 연결을 버린 것인 카운터다. 재전송, RST, 연결 시도 실패는 정상 host에서도 늘어 뺀다.
var checkDropCounters = []string{
	"listen_overflows", "listen_drops", "softnet_dropped",
	"nic_rx_missed", "nic_rx_fifo", "nic_tx_fifo",
	"conntrack_drop", "conntrack_early_drop", "conntrack_insert_failed",
	"udp_rcvbuf_errors", "tcp_memory_pressures", "tcp_abort_on_memory",
}

// checkLinkDownStates는 traffic이 나갈 수 없는 operstate다. tun, WireGuard, Tailscale 같은 가상 interface는 상태를 알리지
// 않아 unknown이므로 여기에 넣지 않는다.
var checkLinkDownStates = []string{"down", "lowerlayerdown", "notpresent"}

// checkNetworkLink는 default route가 나가는 interface의 link 상태다. State는 Linux operstate 이름이고 macOS도 같은 이름으로
// 옮긴다. Carrier는 "1"이나 "0"이고, 읽지 못하면 비어 있다. admin down인 interface의 carrier 파일은 EINVAL을 낸다.
type checkNetworkLink struct {
	State, Carrier string
}

func (link checkNetworkLink) down() bool {
	if link.State == "" || link.State == "unknown" {
		return false
	}
	return slices.Contains(checkLinkDownStates, link.State) || link.Carrier == "0"
}

func (link checkNetworkLink) detail() string {
	if link.Carrier == "0" {
		return "no carrier"
	}
	return link.State
}

// checkBond는 bond 하나와 그 slave다.
type checkBond struct {
	Name string
	// Mode는 bonding 모드 이름(active-backup, 802.3ad 등)이고, Active는 active-backup에서 지금 트래픽을 받는 slave다.
	// Mbps는 커널이 활성 slave로 계산한 bond 속도다. 읽지 못하면 비어 있거나 0이다.
	Mode, Active string
	Mbps         int
	Slaves       []checkBondSlave
}

type checkBondSlave struct {
	Name string
	// MII는 bonding driver가 판정한 slave의 링크 상태(up, down, going back 등)다. 읽지 못하면 비어 있다.
	MII string
	// Mbps는 협상한 속도다. 링크가 없거나 읽지 못하면 0이다.
	Mbps int
}

// checkBondIssues는 이중화나 대역폭을 잃은 slave를 "bond: slave" 꼴로 적는다. 내려간 slave가 있으면 failover할 곳이 없다.
// 다른 slave보다 느린 slave는 active-backup에서 failover하면 bond 전체가 그 속도로 떨어지고, 802.3ad에서는 속도가 다른 포트를
// 한 aggregator로 묶지 않는다. 그래서 평소 bond 속도에는 드러나지 않는 backup slave까지 본다.
func checkBondIssues(bonds []checkBond) (down, slow []string) {
	for _, bond := range bonds {
		// 속도는 MII가 up인 slave끼리만 비교한다. 내려간 slave나 상태를 읽지 못한 slave의 속도는 쓸 수 있는 대역이 아니다.
		fastest := 0
		for _, slave := range bond.Slaves {
			if slave.MII == "up" {
				fastest = max(fastest, slave.Mbps)
			}
		}
		for _, slave := range bond.Slaves {
			switch {
			case slave.MII != "" && slave.MII != "up":
				down = append(down, fmt.Sprintf("%s: %s %s", bond.Name, slave.Name, slave.MII))
			case slave.MII == "up" && slave.Mbps > 0 && slave.Mbps < fastest:
				slow = append(slow, fmt.Sprintf("%s: %s %s < %s", bond.Name, slave.Name, formatLinkSpeed(slave.Mbps), formatLinkSpeed(fastest)))
			}
		}
	}
	return down, slow
}

// checkNIC는 링크가 올라온 물리 NIC 하나다. Advertised와 Partner는 ethtool의 legacy link mode 비트이고, 읽지 못했거나 드라이버가
// 상대 광고를 알리지 않으면 0이다. CarrierChanges는 부팅 뒤 링크가 오르내린 횟수이고 파일이 없으면 -1이다.
type checkNIC struct {
	Name                string
	Mbps                int
	Advertised, Partner uint32
	CarrierChanges      int
	// RxErrors는 부팅 뒤 쌓인 rx_crc_errors와 rx_frame_errors의 합이다. 케이블이나 포트 불량이면 늘어난다.
	// RxErrorsOK는 두 카운터를 모두 읽은 것이다. 하나라도 못 읽은 표본은 증가 판정에 쓰지 않는다.
	RxErrors   uint64
	RxErrorsOK bool
}

// checkLinkModeMbps는 linux/ethtool.h의 legacy link mode 비트(0-31)와 그 속도다. 표에 없는 비트는 최고 속도를 낮게 볼 뿐이라
// 거짓 경고를 내지 않는다.
var checkLinkModeMbps = map[int]int{
	0: 10, 1: 10, 2: 100, 3: 100, 4: 1000, 5: 1000, 12: 10000, 15: 2500, 17: 1000, 18: 10000, 19: 10000, 20: 10000,
	21: 20000, 22: 20000, 23: 40000, 24: 40000, 25: 40000, 26: 40000, 27: 56000, 28: 56000, 29: 56000, 30: 56000, 31: 25000,
}

func checkLinkModeMax(modes uint32) int {
	fastest := 0
	for bit, mbps := range checkLinkModeMbps {
		if modes&(1<<bit) != 0 {
			fastest = max(fastest, mbps)
		}
	}
	return fastest
}

// checkNICMinDrops는 부팅 뒤 링크가 이만큼 끊겼으면 경고하는 횟수다. 스위치 점검처럼 모든 포트가 함께 끊기는 일은 몇 번에
// 그치고, 케이블이나 포트가 불량하면 수십 번 쌓인다.
const checkNICMinDrops = 10

// checkNICIssues는 링크가 올라온 물리 NIC에서 속도, 끊김, 수신 오류 문제를 찾는다. before는 1초 전에 읽은 같은 NIC로, 수신 오류는
// 부팅 뒤 합계만으로는 지금 늘고 있는지 알 수 없어 그 사이에 늘었을 때만 경고한다. slowNames는 bond 경고와 겹치지 않게 넘긴다.
func checkNICIssues(nics, before []checkNIC) (slow, flapping, errors, slowNames []string) {
	previous := map[string]uint64{}
	for _, nic := range before {
		if nic.RxErrorsOK {
			previous[nic.Name] = nic.RxErrors
		}
	}
	for _, nic := range nics {
		if reason := checkNICSlowReason(nic); reason != "" {
			if nic.RxErrors > 0 {
				reason += ", " + T("check.network.nic_rx_total", nic.RxErrors)
			}
			slow = append(slow, fmt.Sprintf("%s %s (%s)", nic.Name, formatLinkSpeed(nic.Mbps), reason))
			slowNames = append(slowNames, nic.Name)
		}
		// carrier_changes는 오를 때와 내릴 때를 모두 세고, 부팅할 때 처음 오른 것도 들어간다.
		if drops := nic.CarrierChanges / 2; drops >= checkNICMinDrops {
			flapping = append(flapping, T("check.network.nic_drops", nic.Name, drops))
		}
		if old, ok := previous[nic.Name]; ok && nic.RxErrorsOK && nic.RxErrors > old {
			errors = append(errors, fmt.Sprintf("%s +%d", nic.Name, nic.RxErrors-old))
		}
	}
	return slow, flapping, errors, slowNames
}

// checkNICSlowReason은 NIC가 낼 수 있는 속도보다 낮게 붙은 이유를 적는다. 양쪽이 모두 광고한 속도보다 낮으면 케이블 불량으로
// 속도를 낮춘 것이다. 상대가 100 Mb/s까지만 광고하면 1 Gb/s 이상을 내는 NIC에서는 거의 늘 잘못 꽂힌 포트다. 10 Gb/s NIC를
// 1 Gb/s 포트에 일부러 꽂는 일은 흔해서, 상대 광고를 모르면 판정하지 않는다.
func checkNICSlowReason(nic checkNIC) string {
	if nic.Mbps <= 0 || nic.Advertised == 0 {
		return ""
	}
	ours := checkLinkModeMax(nic.Advertised)
	if common := checkLinkModeMax(nic.Advertised & nic.Partner); common > nic.Mbps {
		return T("check.network.nic_common_max", formatLinkSpeed(common))
	}
	if nic.Mbps <= 100 && ours >= 1000 {
		if partner := checkLinkModeMax(nic.Partner); partner > 0 {
			return T("check.network.nic_partner_max", formatLinkSpeed(partner))
		}
		return T("check.network.nic_supports", formatLinkSpeed(ours))
	}
	return ""
}

// checkRouteParts는 "gateway dev interface"나 "dev interface" 모양의 route에서 gateway와 interface를 꺼낸다.
func checkRouteParts(route string) (string, string) {
	gateway, iface, found := strings.Cut(" "+route, " dev ")
	if !found {
		return "", ""
	}
	return strings.TrimSpace(gateway), strings.TrimSpace(iface)
}

// checkGatewayAddress는 neighbor table에서 찾을 gateway 주소다. point-to-point route는 gateway가 없거나 0.0.0.0이고,
// macOS는 link#N을 적는다. 그런 route는 neighbor 항목이 없어 찾지 않는다. link-local 주소의 zone은 table에 없어 뗀다.
func checkGatewayAddress(gateway string) (netip.Addr, bool) {
	gateway, _, _ = strings.Cut(gateway, "%")
	address, err := netip.ParseAddr(gateway)
	if err != nil || address.IsUnspecified() {
		return netip.Addr{}, false
	}
	return address.Unmap(), true
}

// checkNeighborProblem은 gateway의 MAC 주소를 확인하지 못한 상태다. 항목이 없으면 아직 보낸 적이 없는 것이라 문제가 아니다.
func checkNeighborProblem(state string) bool {
	return state == traceNeighborFailedState || state == "INCOMPLETE"
}

// waitCheckCounterSample은 sampledAt에서 interval이 지날 때까지 기다린다. 두 번째로 읽고 결과를 넘기기 전에 deadline이
// 오면 기다리지 않고 false를 돌려준다. 그때 카운터는 판정하지 않는다.
func waitCheckCounterSample(ctx context.Context, sampledAt time.Time, interval time.Duration) bool {
	due := sampledAt.Add(interval)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(due.Add(checkCounterMargin)) {
		return false
	}
	timer := time.NewTimer(time.Until(due))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// checkCounterGrowth는 두 번 읽은 사이에 늘어난 drop 카운터를 "이름 +증가량"으로 적는다. 값이 줄었으면 카운터가 초기화된
// 것이라 늘었다고 보지 않는다. NIC 카운터는 두 번 모두 있던 interface만 더한다. 그 사이 생긴 veth의 값이 증가로 보이거나
// 사라진 interface 때문에 합이 줄어 초기화로 보이지 않게 하려는 것이다.
func checkCounterGrowth(previous, current *networkHealth) []string {
	if previous == nil || current == nil || previous.Scope != current.Scope {
		return nil
	}
	both := func(iface string) bool {
		_, before := previous.NICInterfaces[iface]
		_, now := current.NICInterfaces[iface]
		return before && now
	}
	beforeNIC := sumNetworkNICCounters(previous.NICInterfaces, both)
	nowNIC := sumNetworkNICCounters(current.NICInterfaces, both)
	var grown []string
	for _, name := range checkDropCounters {
		before, now := previous.Counters[name], current.Counters[name]
		if strings.HasPrefix(name, "nic_") {
			before, now = beforeNIC[name], nowNIC[name]
		}
		if before.Value != nil && now.Value != nil && *now.Value > *before.Value {
			grown = append(grown, fmt.Sprintf("%s +%d", name, *now.Value-*before.Value))
		}
	}
	return grown
}

func checkCounterNext(grown string) string {
	switch {
	case strings.HasPrefix(grown, "listen_"):
		return "edc listen"
	case strings.HasPrefix(grown, "nic_"):
		return "edc net interfaces"
	}
	return "edc top"
}
