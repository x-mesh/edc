package edc

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// IPv6 방화벽, sshd 포워딩 설정, container 탈출 설정, 지속 실행 위치를 본다. 2026-11-13 jw-server, okrr-intranet-1,
// okrr-intranet-slackbot-1에서 IPv6·포워딩·container 신호는 0건이었고, 지속 실행 위치는 jw-server에서 관리자가 바꾼 3건이었다.

// auditPublicIPv6는 인터넷에서 닿는 IPv6 주소다. ULA(fc00::/7, Tailscale의 fd7a::/48 포함)와 link-local은 뺀다.
func auditPublicIPv6(addrs []netip.Addr) []netip.Addr {
	var public []netip.Addr
	for _, addr := range addrs {
		addr = addr.WithZone("")
		if addr.Is6() && !addr.Is4In6() && addr.IsGlobalUnicast() && !addr.IsPrivate() {
			public = append(public, addr)
		}
	}
	return public
}

func auditIPv6Open(facts auditFacts) Result {
	const id = "net.ipv6_open"
	if errors.Is(facts.FirewallErr, errAuditNoFirewallTool) {
		return auditResult(id, StatusSkip, T("audit.skip.no_firewall_tool"))
	}
	if facts.FirewallErr != nil {
		return auditSkip(id, cmp.Or(facts.FirewallSource, "nft/ip6tables-save"), facts.FirewallErr)
	}
	if facts.AddrsErr != nil {
		return auditSkip(id, "interfaces", facts.AddrsErr)
	}
	public := auditPublicIPv6(facts.Addrs)
	if len(public) == 0 {
		return auditResult(id, StatusPass, T("audit.net.ipv6_none"))
	}
	addresses := make([]string, 0, len(public))
	for _, addr := range public {
		addresses = append(addresses, addr.String())
	}
	firewall := facts.Firewall
	if !firewall.V6Known {
		return auditResult(id, StatusSkip, T("audit.net.ipv6_unknown"))
	}
	switch {
	case firewall.V6Drops && firewall.ALF:
		return auditResult(id, StatusPass, T("audit.net.ipv6_blocks", firewall.Tool))
	case firewall.V6Drops:
		return auditResult(id, StatusPass, T("audit.net.ipv6_drops", firewall.V6Chains, firewall.V6Rules))
	case firewall.perApp():
		// ALF는 주소 family를 나누지 않는다. IPv4만 막고 IPv6를 열어 두는 틈이 생기지 않는다.
		return auditResult(id, StatusPass, T("audit.net.ipv6_app_filter"))
	case firewall.PFUnknown:
		return auditResult(id, StatusSkip, T("audit.net.pf_anchor_unknown", firewall.PFAnchored))
	}
	var listeners []string
	for _, socket := range facts.Listen {
		if socket.Proto != "tcp" && socket.Proto != "udp" {
			continue
		}
		// *는 IPv4도 받는 IPv6 wildcard이고, ::는 IPv6만 받는 wildcard다.
		address, err := netip.ParseAddr(socket.Address)
		if socket.Address != "*" && (err != nil || !(address == netip.IPv6Unspecified() || slices.Contains(public, address.WithZone("")))) {
			continue
		}
		line := fmt.Sprintf("%s [%s]:%d", socket.Proto, socket.Address, socket.Port)
		if socket.Process != "" {
			line += "  " + socket.Process
		}
		if !slices.Contains(listeners, line) {
			listeners = append(listeners, line)
		}
	}
	if len(listeners) == 0 && facts.ListenPartial {
		return auditResult(id, StatusSkip, T("audit.net.listen_partial"))
	}
	if len(listeners) == 0 {
		return auditResult(id, StatusPass, T("audit.net.ipv6_no_listen", strings.Join(addresses, ", ")))
	}
	result := auditResult(id, StatusWarn, T("audit.net.ipv6_open", strings.Join(addresses, ", "), len(listeners)))
	rules := T("audit.net.ipv6_rules", firewall.Tool, firewall.V6Chains, firewall.V6Rules) + "\n" + T("audit.net.ipv4_rules", firewall.Drops)
	if firewall.ALF {
		rules = firewall.Detail
	}
	result.Evidence = []Evidence{
		{Label: T("audit.evidence.values"), Value: rules},
		{Label: T("audit.evidence.sockets"), Value: strings.Join(listeners, "\n")},
	}
	result.Warnings = []string{T("audit.net.cloud_note")}
	if facts.ListenPartial {
		result.Warnings = append(result.Warnings, T("audit.net.listen_partial"))
	}
	switch {
	case firewall.ALF:
		result.Next = "sudo pfctl -s rules"
	case firewall.Tool == "iptables":
		result.Next = "sudo ip6tables -S INPUT"
	default:
		result.Next = "sudo nft list ruleset | grep -B2 -A6 'hook input'"
	}
	return result
}

func readHostInterfaceAddrs() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var result []netip.Addr
	for _, addr := range addrs {
		var ip net.IP
		switch value := addr.(type) {
		case *net.IPNet:
			ip = value.IP
		case *net.IPAddr:
			ip = value.IP
		}
		if parsed, ok := netip.AddrFromSlice(ip); ok {
			result = append(result, parsed)
		}
	}
	return result, nil
}

// auditDockerPublished는 docker가 모든 주소에 publish한 포트다. 방화벽이 들어오는 트래픽을 막는다고 판정해도 이 포트는 DNAT되어
// FORWARD를 지나므로 INPUT 차단이 적용되지 않는다. listen 목록에 있는 민감 포트는 net.exposed가 따로 판정한다.
func auditDockerPublished(facts auditFacts) string {
	if facts.FirewallErr != nil || !facts.Firewall.Drops {
		return ""
	}
	var ports []int
	listened := map[int]bool{}
	add := func(port int) {
		if !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}
	for _, socket := range facts.Listen {
		listened[socket.Port] = true
		if _, sensitive := auditSensitivePorts[socket.Port]; !sensitive && socket.Process == "docker-proxy" && listenBindingScope(socket.Proto, socket.Address) == "all" {
			add(socket.Port)
		}
	}
	// userland-proxy=false면 docker-proxy 없이 DNAT 규칙만 있어 listen 목록에 포트가 없다. 민감 포트도 net.exposed가 보지 못한다.
	for _, container := range facts.Containers {
		for _, port := range container.Published {
			if _, sensitive := auditSensitivePorts[port]; !sensitive || !listened[port] {
				add(port)
			}
		}
	}
	if len(ports) == 0 {
		return ""
	}
	slices.Sort(ports)
	labels := make([]string, 0, len(ports))
	for _, port := range ports {
		labels = append(labels, strconv.Itoa(port))
	}
	return T("audit.net.docker_published", strings.Join(labels, ", "))
}

func auditSSHForwarding(facts auditFacts) Result {
	const id = "ssh.forwarding"
	if result, skip := auditSSHConfigSkip(id, facts); skip {
		return result
	}
	gateway, _ := facts.SSHD.value("gatewayports", "no")
	tunnel, _ := facts.SSHD.value("permittunnel", "no")
	forwarding, _ := facts.SSHD.value("allowtcpforwarding", "yes")
	settings := []sshdDefault{{"gatewayports", "no", ""}, {"permittunnel", "no", ""}, {"allowtcpforwarding", "yes", ""}}
	var open []string
	// GatewayPorts yes면 ssh -R로 연 포트가 loopback이 아니라 모든 인터페이스에서 들린다. clientspecified는 client가 주소를 고른다.
	// AllowTcpForwarding이 no나 local이면 ssh -R 자체가 거부되어 GatewayPorts가 쓰이지 않는다.
	if (gateway == "yes" || gateway == "clientspecified") && forwarding != "no" && forwarding != "local" {
		settings[0].advice = T("audit.ssh.advice_gateway")
		open = append(open, "GatewayPorts "+gateway)
	}
	if tunnel != "no" {
		settings[1].advice = T("audit.ssh.advice_tunnel")
		open = append(open, "PermitTunnel "+tunnel)
	}
	var result Result
	if len(open) == 0 {
		result = auditResult(id, StatusPass, T("audit.ssh.forwarding_ok", gateway, tunnel))
	} else {
		result = auditResult(id, StatusWarn, T("audit.ssh.forwarding_bad", strings.Join(open, ", ")))
		result.Next = "sudo sshd -T | grep -Ei '^(gatewayports|permittunnel|allowtcpforwarding) '"
	}
	result.Evidence = []Evidence{auditSSHDEvidence(facts.SSHD, settings...)}
	return auditSSHMatchWarning(result, facts)
}

type auditContainerMount struct {
	Source, Destination string
	RW                  bool
}

// auditContainer는 실행 중인 docker·containerd container에서 호스트로 빠져나올 수 있는 설정이다.
type auditContainer struct {
	Name, Image string
	Privileged  bool
	PidMode     string
	CapAdd      []string
	Mounts      []auditContainerMount
	// Published는 모든 주소에 publish한 호스트 포트다.
	Published []int
}

type auditAPIContainer struct {
	Name   string `json:"Name"`
	Config struct {
		Image string `json:"Image"`
	} `json:"Config"`
	HostConfig struct {
		Privileged bool     `json:"Privileged"`
		PidMode    string   `json:"PidMode"`
		CapAdd     []string `json:"CapAdd"`
	} `json:"HostConfig"`
	Mounts []struct {
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
	} `json:"NetworkSettings"`
}

// auditPublishedPorts는 모든 주소에 묶인 호스트 포트다. HostIp가 비어 있으면 docker는 모든 주소에 묶는다.
func auditPublishedPorts(inspect auditAPIContainer) []int {
	var ports []int
	for _, bindings := range inspect.NetworkSettings.Ports {
		for _, binding := range bindings {
			port, err := strconv.Atoi(binding.HostPort)
			if err != nil || (binding.HostIP != "" && binding.HostIP != "0.0.0.0" && binding.HostIP != "::") || slices.Contains(ports, port) {
				continue
			}
			ports = append(ports, port)
		}
	}
	slices.Sort(ports)
	return ports
}

// readHostAuditContainers는 docker API로 실행 중인 container를 읽는다. socket은 edc ctr, edc listen과 같은 순서로 고르고, 고른
// socket이 없으면 fs.ErrNotExist다. 고를 수 없는 context는 Engine이 없는 host가 아니므로 그 이유를 돌려준다.
func readHostAuditContainers(ctx context.Context) ([]auditContainer, error) {
	socket, err := ctrSocketEndpoint()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(socket); err != nil {
		return nil, err
	}
	engine := newCtrEngine(socket)
	data, err := engine.get(ctx, "/containers/json", ctrJSONLimit)
	if err != nil {
		return nil, err
	}
	var rows []ctrAPIContainer
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	containers := make([]auditContainer, 0, len(rows))
	for _, row := range rows {
		data, err := engine.get(ctx, "/containers/"+ctrSegment(row.ID)+"/json", ctrJSONLimit)
		if err != nil {
			// 그 사이에 끝난 container는 볼 것이 없다.
			if ctrHTTPStatus(err, 404) {
				continue
			}
			return nil, err
		}
		var inspect auditAPIContainer
		if err := json.Unmarshal(data, &inspect); err != nil {
			return nil, err
		}
		container := auditContainer{Name: strings.TrimPrefix(inspect.Name, "/"), Image: inspect.Config.Image, Privileged: inspect.HostConfig.Privileged,
			PidMode: inspect.HostConfig.PidMode, CapAdd: inspect.HostConfig.CapAdd, Published: auditPublishedPorts(inspect)}
		for _, mount := range inspect.Mounts {
			container.Mounts = append(container.Mounts, auditContainerMount{Source: mount.Source, Destination: mount.Destination, RW: mount.RW})
		}
		containers = append(containers, container)
	}
	return containers, nil
}

// auditRiskyCaps는 container에서 호스트로 빠져나오는 데 쓰이는 capability다. ALL은 모든 capability다.
var auditRiskyCaps = []string{"ALL", "SYS_ADMIN", "SYS_MODULE", "SYS_PTRACE", "SYS_RAWIO", "DAC_READ_SEARCH"}

// auditContainerRisks는 호스트 root로 이어지는 설정이다. host network는 격리를 줄이지만 그것만으로 빠져나오지는 못해 보지 않는다.
func auditContainerRisks(container auditContainer) []string {
	var risks []string
	if container.Privileged {
		risks = append(risks, T("audit.ctr.risk_privileged"))
	}
	if container.PidMode == "host" {
		risks = append(risks, T("audit.ctr.risk_host_pid"))
	}
	for _, capability := range container.CapAdd {
		name := strings.TrimPrefix(strings.ToUpper(capability), "CAP_")
		if slices.Contains(auditRiskyCaps, name) {
			risks = append(risks, T("audit.ctr.risk_cap", name))
		}
	}
	for _, mount := range container.Mounts {
		switch {
		case slices.Contains(auditDockerSockets, mount.Source) || auditIsContainerdSocket(mount.Source):
			risks = append(risks, T("audit.ctr.risk_docker_sock", mount.Source, mount.Destination))
		case mount.Source == "/" && mount.RW:
			risks = append(risks, T("audit.ctr.risk_root_mount", mount.Destination))
		}
	}
	return risks
}

func auditContainerEscape(facts auditFacts) Result {
	const id = "docker.escape"
	if errors.Is(facts.ContainersErr, fs.ErrNotExist) {
		return auditResult(id, StatusPass, T("audit.ctr.escape_none"))
	}
	if facts.ContainersErr != nil {
		return auditSkip(id, "docker", facts.ContainersErr)
	}
	var items []string
	var first string
	for _, container := range facts.Containers {
		risks := auditContainerRisks(container)
		if len(risks) == 0 {
			continue
		}
		first = cmp.Or(first, container.Name)
		items = append(items, auditItem(container.Name+"  "+container.Image, nil, risks))
	}
	if len(items) == 0 {
		return auditResult(id, StatusPass, T("audit.ctr.escape_ok", len(facts.Containers)))
	}
	result := auditResult(id, StatusWarn, T("audit.ctr.escape_bad", len(items)))
	result.Evidence = []Evidence{{Label: T("audit.evidence.containers"), Value: strings.Join(items, "\n")}}
	result.Next = "docker inspect " + first
	return result
}

// auditContainerdSocket은 containerd의 API socket이다. mount한 container는 docker socket처럼 호스트에 container를 띄울 수 있다.
const auditContainerdSocket = "/run/containerd/containerd.sock"

// auditContainerdTaskDirs는 containerd가 실행 중인 container마다 OCI 설정을 두는 곳이다. k3s는 자기 containerd를 따로 띄운다.
var auditContainerdTaskDirs = []string{"/run/containerd/io.containerd.runtime.v2.task", "/run/k3s/containerd/io.containerd.runtime.v2.task"}

// auditContainerdShown은 containerd.escape 근거에 적는 container 수다.
const auditContainerdShown = 10

type auditContainerdContainer struct {
	Namespace, ID string
	// Socket은 이 container를 띄운 containerd의 socket이다. ctr은 기본 socket만 보므로 k3s container는 이 경로를 알려 줘야 찾는다.
	Socket string
	auditContainer
}

// auditOCIHostPID는 OCI 설정의 pid namespace path가 호스트의 PID namespace인지다. path의 링크 대상을 호스트 PID namespace의 inode와 비교한다.
// 링크를 읽지 못하면 path가 /proc/1/ns/pid일 때만 호스트로 본다.
func auditOCIHostPID(sources auditSources, path string) bool {
	// path가 비면 새 namespace를 만든다.
	if path == "" {
		return false
	}
	if path == "/proc/1/ns/pid" {
		return true
	}
	target, err := os.Readlink(sources.file(path))
	return err == nil && target == auditHostPIDNamespace
}

// auditIsContainerdSocket은 path가 containerd나 k3s containerd의 API socket인지다. 둘 다 mount하면 호스트에 container를 띄울 수 있다.
func auditIsContainerdSocket(path string) bool {
	for _, socket := range auditContainerdSockets {
		if path == socket {
			return true
		}
	}
	return false
}

// auditContainerdSockets는 task 디렉터리마다 그 containerd의 socket이다.
var auditContainerdSockets = map[string]string{
	"/run/containerd/io.containerd.runtime.v2.task":     auditContainerdSocket,
	"/run/k3s/containerd/io.containerd.runtime.v2.task": "/run/k3s/containerd/containerd.sock",
}

// auditContainerd는 containerd task 디렉터리에서 읽은 container다. Err가 fs.ErrNotExist면 task 디렉터리가 없는 호스트다.
// Unreadable은 읽지 못했거나 JSON이 아니거나 ctrJSONLimit보다 커서 판정하지 않은 config.json 수다.
type auditContainerd struct {
	Containers []auditContainerdContainer
	Unreadable int
	Source     string
	Err        error
}

type auditOCIConfig struct {
	Process struct {
		Capabilities struct {
			Effective []string `json:"effective"`
		} `json:"capabilities"`
	} `json:"process"`
	Linux struct {
		Namespaces []struct {
			Type string `json:"type"`
			Path string `json:"path"`
		} `json:"namespaces"`
	} `json:"linux"`
	Mounts []struct {
		Source      string   `json:"source"`
		Destination string   `json:"destination"`
		Options     []string `json:"options"`
	} `json:"mounts"`
	Annotations map[string]string `json:"annotations"`
}

// collectAuditContainerd는 task 디렉터리의 <namespace>/<id>/config.json을 읽는다. 디렉터리가 있어도 root가 아니면 나열하지 못하므로
// 존재 여부는 Stat이 아니라 나열한 결과로 가른다.
func collectAuditContainerd(sources auditSources, facts *auditFacts) {
	containerd := &facts.Containerd
	found := false
	for _, dir := range auditContainerdTaskDirs {
		namespaces, err := os.ReadDir(sources.file(dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			containerd.Source, containerd.Err = dir, err
			return
		}
		found = true
		for _, namespace := range namespaces {
			// moby는 docker가 만든 container다. docker.escape가 docker API로 본다.
			if !namespace.IsDir() || namespace.Name() == "moby" {
				continue
			}
			namespaceDir := filepath.Join(dir, namespace.Name())
			ids, err := os.ReadDir(sources.file(namespaceDir))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				containerd.Source, containerd.Err = namespaceDir, err
				return
			}
			for _, id := range ids {
				if !id.IsDir() {
					continue
				}
				container, sandbox, err := readAuditContainerdConfig(sources, filepath.Join(namespaceDir, id.Name(), "config.json"))
				// 나열한 뒤에 끝난 container는 config.json이 없다.
				if errors.Is(err, fs.ErrNotExist) || sandbox {
					continue
				}
				if err != nil {
					containerd.Unreadable++
					continue
				}
				container.Name = cmp.Or(container.Name, namespace.Name()+"/"+id.Name())
				containerd.Containers = append(containerd.Containers, auditContainerdContainer{Namespace: namespace.Name(), ID: id.Name(), Socket: auditContainerdSockets[dir], auditContainer: container})
			}
		}
	}
	if !found {
		containerd.Err = fs.ErrNotExist
	}
}

// readAuditContainerdConfig는 OCI 설정을 auditContainer로 바꾼다. sandbox면 pod의 pause container라 판정하지 않는다.
func readAuditContainerdConfig(sources auditSources, path string) (auditContainer, bool, error) {
	file, err := os.Open(sources.file(path))
	if err != nil {
		return auditContainer{}, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, ctrJSONLimit+1))
	if err != nil {
		return auditContainer{}, false, err
	}
	if len(data) > ctrJSONLimit {
		return auditContainer{}, false, fmt.Errorf("%s is larger than %d bytes", path, ctrJSONLimit)
	}
	var config auditOCIConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return auditContainer{}, false, err
	}
	annotations := config.Annotations
	if annotations["io.kubernetes.cri.container-type"] == "sandbox" {
		return auditContainer{}, true, nil
	}
	container := auditContainer{Image: annotations["io.kubernetes.cri.image-name"]}
	if name := annotations["io.kubernetes.cri.container-name"]; name != "" {
		container.Name = annotations["io.kubernetes.cri.sandbox-namespace"] + "/" + annotations["io.kubernetes.cri.sandbox-name"] + "/" + name
	}
	// OCI 설정에는 privileged 표시가 없다. ALL을 뺀 위험한 capability를 모두 가지면 privileged로 보고, capability를 따로 적지 않는다.
	var effective []string
	for _, capability := range config.Process.Capabilities.Effective {
		effective = append(effective, strings.TrimPrefix(strings.ToUpper(capability), "CAP_"))
	}
	container.Privileged = true
	for _, name := range auditRiskyCaps {
		if name != "ALL" && !slices.Contains(effective, name) {
			container.Privileged = false
		}
	}
	if !container.Privileged {
		for _, name := range effective {
			if slices.Contains(auditRiskyCaps, name) {
				container.CapAdd = append(container.CapAdd, name)
			}
		}
	}
	// 호스트 PID namespace를 쓰면 pid 항목이 없거나 path가 호스트의 namespace다. path는 1번 process가 아니어도 호스트 namespace의
	// 다른 process를 가리킬 수 있어 namespace 번호로 비교한다. pod의 pause container를 가리키는 path는 호스트 namespace가 아니다.
	container.PidMode = "host"
	for _, namespace := range config.Linux.Namespaces {
		if namespace.Type == "pid" && !auditOCIHostPID(sources, namespace.Path) {
			container.PidMode = ""
		}
	}
	for _, mount := range config.Mounts {
		container.Mounts = append(container.Mounts, auditContainerMount{Source: mount.Source, Destination: mount.Destination, RW: !slices.Contains(mount.Options, "ro")})
	}
	return container, false, nil
}

func auditContainerdEscape(facts auditFacts) Result {
	const id = "containerd.escape"
	containerd := facts.Containerd
	if errors.Is(containerd.Err, fs.ErrNotExist) {
		return auditResult(id, StatusPass, T("audit.ctr.containerd_none"))
	}
	if containerd.Err != nil {
		return auditSkip(id, containerd.Source, containerd.Err)
	}
	if len(containerd.Containers) == 0 && containerd.Unreadable > 0 {
		return auditResult(id, StatusSkip, T("audit.ctr.containerd_unreadable", containerd.Unreadable))
	}
	var items []string
	var risky []auditContainerdContainer
	for _, container := range containerd.Containers {
		risks := auditContainerRisks(container.auditContainer)
		if len(risks) == 0 {
			continue
		}
		risky = append(risky, container)
		if len(items) < auditContainerdShown {
			head := container.Name
			if container.Image != "" {
				head += "  " + container.Image
			}
			items = append(items, auditItem(head, nil, risks))
		}
	}
	var result Result
	if len(risky) == 0 {
		result = auditResult(id, StatusPass, T("audit.ctr.escape_ok", len(containerd.Containers)))
	} else {
		result = auditResult(id, StatusWarn, T("audit.ctr.escape_bad", len(risky)))
		if extra := len(risky) - auditContainerdShown; extra > 0 {
			items = append(items, fmt.Sprintf("+%d", extra))
		}
		result.Evidence = []Evidence{{Label: T("audit.evidence.containers"), Value: strings.Join(items, "\n")}}
		address := ""
		if risky[0].Socket != auditContainerdSockets[auditContainerdTaskDirs[0]] {
			address = " --address " + quoteLocalShellWord(risky[0].Socket)
		}
		result.Next = "ctr" + address + " -n " + quoteLocalShellWord(risky[0].Namespace) + " containers info " + quoteLocalShellWord(risky[0].ID)
	}
	if containerd.Unreadable > 0 {
		result.Warnings = append(result.Warnings, T("audit.ctr.containerd_unreadable", containerd.Unreadable))
	}
	return result
}

// 지속 실행 위치는 로그인, 부팅, 정해진 시각에 명령을 실행하는 파일이다. 침입자는 여기에 명령을 넣어 다시 들어온다.
var (
	auditPersistFiles = []string{"/etc/crontab", "/etc/rc.local", "/etc/profile", "/etc/bash.bashrc", "/etc/environment",
		"/etc/ld.so.conf", "/etc/sudoers", "/etc/ssh/sshd_config"}
	auditPersistDirs = []string{"/etc/cron.d", "/etc/cron.hourly", "/etc/cron.daily", "/etc/cron.weekly", "/etc/cron.monthly",
		"/var/spool/cron", "/etc/systemd/system", "/etc/init.d", "/etc/profile.d", "/etc/ld.so.conf.d", "/etc/sudoers.d",
		"/etc/pam.d", "/etc/udev/rules.d", "/etc/update-motd.d", "/etc/ssh/sshd_config.d", "/etc/xdg/autostart"}
	auditPersistHomeFiles = []string{".bashrc", ".bash_profile", ".bash_login", ".profile", ".zshrc", ".zprofile", ".ssh/rc"}
	auditPersistHomeDirs  = []string{".config/systemd/user", ".config/autostart"}
)

// auditPersistPaths는 OS마다 다른 지속 실행 위치다. homeFiles와 homeDirs는 로그인 계정의 홈 안의 경로다.
type auditPersistPaths struct {
	files, dirs, homeFiles, homeDirs []string
}

// auditPersistWindow는 바뀐 지속 실행 위치를 알리는 기간이다. ssh.key_changed와 같다.
const auditPersistWindow = 7 * 24 * time.Hour

// auditUpgradeSkew는 패키지 업그레이드가 그 패키지의 파일을 바꾼 것으로 보는 시각 차이다. postinst가 몇 분 뒤에 권한을 바꾸기도 한다.
const auditUpgradeSkew = time.Hour

type auditPersistFile struct {
	Path    string
	Changed time.Time
	Owner   string
	// Program은 launchd plist가 실행하는 프로그램이다.
	Program string
}

type auditPersist struct {
	Checked  int
	Files    []auditPersistFile
	Upgraded int
}

func collectAuditPersist(sources auditSources, facts *auditFacts) {
	persist := &facts.Persist
	since := facts.Now.Add(-auditPersistWindow)
	paths := auditPersistPaths{auditPersistFiles, auditPersistDirs, auditPersistHomeFiles, auditPersistHomeDirs}
	if sources.persistPaths != nil {
		paths = *sources.persistPaths
	}
	var changed []auditPersistFile
	look := func(path string) {
		info, err := os.Lstat(sources.file(path))
		if err != nil || info.IsDir() {
			return
		}
		persist.Checked++
		at := info.ModTime()
		if sources.ctime != nil {
			if ctime, ok := sources.ctime(info); ok && ctime.After(at) {
				at = ctime
			}
		}
		if !at.Before(since) {
			changed = append(changed, auditPersistFile{Path: path, Changed: at})
		}
	}
	walk := func(dir string) {
		_ = filepath.WalkDir(sources.file(dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(sources.file("/"), path)
			if err == nil {
				look("/" + relative)
			}
			return nil
		})
	}
	for _, path := range paths.files {
		look(path)
	}
	for _, dir := range paths.dirs {
		walk(dir)
	}
	if facts.PasswdErr == nil {
		for _, account := range facts.Passwd {
			if !sources.loginAccount(account) || account.Home == "" || strings.HasSuffix(account.Shell, "nologin") || strings.HasSuffix(account.Shell, "false") {
				continue
			}
			for _, name := range paths.homeFiles {
				look(filepath.Join(account.Home, name))
			}
			for _, name := range paths.homeDirs {
				walk(filepath.Join(account.Home, name))
			}
		}
	}
	if len(changed) == 0 {
		return
	}
	var owners map[string]string
	// macOS에는 dpkg가 없다. 업그레이드를 거르지 않고 바뀐 파일을 모두 알린다.
	if sources.persistPaths == nil {
		changedPaths := make([]string, 0, len(changed))
		for _, file := range changed {
			changedPaths = append(changedPaths, file.Path)
		}
		owners, _ = auditDpkgOwners(sources, changedPaths)
	}
	for _, file := range changed {
		file.Owner = owners[file.Path]
		// 패키지 업그레이드는 그 패키지의 설정과 스크립트를 함께 바꾼다. dpkg가 .list를 고친 때와 가까우면 업그레이드가 바꾼 것이다.
		if file.Owner != "" && auditChangedWithPackage(sources, file.Owner, file.Changed) {
			persist.Upgraded++
			continue
		}
		// 바뀐 plist만 plutil로 읽는다. 무엇을 실행하는지 보여야 앱 업데이트인지 가릴 수 있다.
		if sources.launchdProgram != nil && strings.HasSuffix(file.Path, ".plist") {
			if program, err := sources.launchdProgram(sources.file(file.Path)); err == nil {
				file.Program = program
			}
		}
		persist.Files = append(persist.Files, file)
	}
	slices.SortFunc(persist.Files, func(a, b auditPersistFile) int { return b.Changed.Compare(a.Changed) })
}

func auditChangedWithPackage(sources auditSources, owner string, changed time.Time) bool {
	lists, _ := filepath.Glob(sources.file("/var/lib/dpkg/info/" + owner + ".list"))
	arch, _ := filepath.Glob(sources.file("/var/lib/dpkg/info/" + owner + ":*.list"))
	for _, list := range append(lists, arch...) {
		info, err := os.Stat(list)
		if err == nil && changed.Sub(info.ModTime()).Abs() <= auditUpgradeSkew {
			return true
		}
	}
	return false
}

// auditLoginBefore는 그 시각 바로 전의 wtmp 로그인이다. 그 로그인에서 파일을 바꿨을 가능성이 가장 크다.
func auditLoginBefore(facts auditFacts, at time.Time) string {
	if facts.LoginErr != nil {
		return ""
	}
	var previous auditLogin
	found := false
	for _, session := range facts.Logins.Sessions {
		if !session.Start.After(at) && (!found || session.Start.After(previous.Start)) {
			previous, found = session, true
		}
	}
	if !found {
		return T("audit.ssh.key_no_login")
	}
	host := previous.Host
	if host == "" {
		host = "-"
	}
	return T("audit.ssh.key_login", previous.User, auditLoginTime(previous.Start), previous.Line, host)
}

func auditPersistChanged(facts auditFacts) Result {
	const id = "persist.changed"
	persist := facts.Persist
	var result Result
	if len(persist.Files) == 0 {
		result = auditResult(id, StatusPass, T("audit.persist.changed_ok", persist.Checked))
	} else {
		result = auditResult(id, StatusWarn, T("audit.persist.changed_bad", len(persist.Files)))
		items := make([]string, 0, min(len(persist.Files), auditProcessShown)+1)
		for _, file := range persist.Files[:min(len(persist.Files), auditProcessShown)] {
			owner := T("audit.proc.lib_no_package")
			switch {
			case file.Owner != "":
				owner = T("audit.proc.lib_package", file.Owner)
			// macOS에는 dpkg가 없어 패키지에 속하지 않는다고 말할 수 없다.
			case facts.Mac != nil:
				owner = ""
			}
			program := ""
			if file.Program != "" {
				program = T("audit.persist.program", file.Program)
			}
			items = append(items, auditItem(file.Path, []string{T("audit.ssh.key_changed_at", auditLoginTime(file.Changed)), program, auditLoginBefore(facts, file.Changed)}, []string{owner}))
		}
		if extra := len(persist.Files) - auditProcessShown; extra > 0 {
			items = append(items, fmt.Sprintf("+%d", extra))
		}
		result.Evidence = []Evidence{{Label: T("audit.evidence.files"), Value: strings.Join(items, "\n")}}
		result.Next = "ls -la --time-style=full-iso " + quoteLocalShellWord(persist.Files[0].Path)
		// macOS의 ls에는 --time-style이 없다. -T가 초까지 적는다.
		if facts.Mac != nil {
			result.Next = "ls -laT " + quoteLocalShellWord(persist.Files[0].Path)
		}
	}
	if persist.Upgraded > 0 {
		result.Warnings = append(result.Warnings, T("audit.persist.upgraded", persist.Upgraded))
	}
	if !facts.Root {
		notRoot := T("audit.persist.not_root")
		if facts.Mac != nil {
			notRoot = T("audit.persist.not_root_mac")
		}
		result.Warnings = append(result.Warnings, notRoot)
	}
	return result
}
