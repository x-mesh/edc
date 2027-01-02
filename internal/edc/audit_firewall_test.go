package edc

import (
	"strings"
	"testing"
)

// 어떤 규칙도 따로 지정하지 않은 포트로 오는 새 TCP 연결을 막는지 본다.
func TestFirewallVerdictFollowsTheRuleOrder(t *testing.T) {
	nft := func(family, policy, rules string, extra ...string) string {
		return "table " + family + " filter {\n" + strings.Join(extra, "") + "\tchain input {\n\t\ttype filter hook input priority filter; policy " + policy + ";\n\t\t" +
			strings.ReplaceAll(rules, "; ", "\n\t\t") + "\n\t}\n}\n"
	}
	sub := func(rules string) string {
		return "\tchain sub {\n\t\t" + strings.ReplaceAll(rules, "; ", "\n\t\t") + "\n\t}\n"
	}
	for _, test := range []struct {
		name, text string
		v4, v6     bool
	}{
		{"only ip6 drops", nft("ip6", "drop", "tcp dport 22 accept"), false, true},
		{"ip accepts and ip6 drops", nft("ip", "accept", "tcp dport 22 accept") + nft("ip6", "drop", "tcp dport 22 accept"), false, true},
		{"ip drops and ip6 accepts", nft("ip", "drop", "tcp dport 22 accept") + nft("ip6", "accept", ""), true, false},
		{"accept before drop", nft("inet", "accept", "ct state established,related accept; accept; drop"), false, false},
		{"accept under a drop policy", nft("inet", "drop", "counter packets 3 bytes 180 accept"), false, false},
		{"logged accept", nft("inet", "drop", `log prefix "in drop " level info accept`), false, false},
		{"commented accept", nft("inet", "drop", `accept comment "drop later"`), false, false},
		{"every TCP connection", nft("inet", "accept", "meta l4proto tcp accept; drop"), false, false},
		{"every new connection", nft("inet", "drop", "ct state { established, new } accept"), false, false},
		{"only established", nft("inet", "drop", "ct state established,related accept"), true, true},
		{"only other protocols", nft("inet", "drop", "meta l4proto udp accept; iifname \"lo\" accept"), true, true},
		{"every new connection dropped", nft("inet", "accept", "ct state new drop"), true, true},
		{"IPv4 TCP accepted in inet", nft("inet", "drop", "ip protocol tcp accept"), false, true},
		{"IPv6 TCP accepted in inet", nft("inet", "drop", "ip6 nexthdr tcp accept"), true, false},
		{"IPv4 accepted in inet", nft("inet", "drop", "meta nfproto ipv4 accept"), false, true},
		{"IPv6 accepted in inet", nft("inet", "drop", "meta nfproto ipv6 meta l4proto tcp accept"), true, false},
		{"IPv4 dropped in inet", nft("inet", "accept", "meta nfproto ipv4 drop"), true, false},
		{"TCP dropped, then the rest", nft("inet", "accept", "meta l4proto tcp drop; drop"), true, true},
		{"only TCP dropped", nft("inet", "accept", "meta l4proto tcp drop"), false, false},
		{"drop before accept", nft("inet", "accept", "tcp dport 22 accept; drop; accept"), true, true},
		{"jump to accept", nft("inet", "drop", "jump sub", sub("accept")), false, false},
		{"jump returns", nft("inet", "drop", "jump sub", sub("tcp dport 22 accept; return; accept")), true, true},
		{"jump returns for local addresses", nft("inet", "accept", "jump sub", sub("fib daddr type local return; drop")), false, false},
		{"jump returns under a drop policy", nft("inet", "drop", "jump sub", sub("fib daddr type local return; drop")), true, true},
		{"jump to drop", nft("inet", "accept", "jump sub", sub("tcp dport 22 accept; drop")), true, true},
		{"goto does not come back", nft("inet", "drop", "goto sub; accept", sub("tcp dport 22 accept")), true, true},
		{"jump on a port", nft("inet", "drop", "tcp dport 22 jump sub", sub("accept")), true, true},
		{"jump loop", nft("inet", "drop", "jump sub", sub("jump sub")), true, true},
		{"same chain name in another table", nft("ip", "drop", "jump sub", sub("return")) + nft("ip6", "drop", "jump sub", sub("accept")), true, false},
		{"one of two chains drops", nft("inet", "accept", "accept") + nft("ip", "drop", ""), true, false},
		{"bridge", nft("bridge", "drop", ""), false, false},
		{"arp", nft("arp", "drop", ""), false, false},
	} {
		t.Run("nft "+test.name, func(t *testing.T) {
			if got := parseNftInputChains(test.text); got.Drops != test.v4 || got.V6Drops != test.v6 {
				t.Errorf("drops IPv4 %t IPv6 %t, want %t %t\n%s", got.Drops, got.V6Drops, test.v4, test.v6, test.text)
			}
		})
	}
	if got, want := parseNftInputChains(nft("bridge", "drop", "accept")+nft("arp", "drop", "accept")+nft("ip6", "drop", "tcp dport 22 accept; accept")+nft("ip", "drop", "accept")),
		(auditFirewall{Tool: "nftables", Chains: 2, Rules: 3, V6Known: true, V6Chains: 1, V6Rules: 2}); got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
	for _, test := range []struct {
		name, policy, rules string
		drops               bool
	}{
		{"policy", "DROP", "-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT", true},
		{"accept before reject", "ACCEPT", "-A INPUT -j ACCEPT; -A INPUT -j REJECT --reject-with icmp-port-unreachable", false},
		{"commented accept", "DROP", `-A INPUT -m comment --comment "let all in" -j ACCEPT`, false},
		{"commented reject", "ACCEPT", `-A INPUT -m comment --comment last -j REJECT --reject-with icmp-port-unreachable`, true},
		{"every TCP connection", "DROP", "-A INPUT -p tcp -j ACCEPT", false},
		{"every new connection", "DROP", "-A INPUT -m conntrack --ctstate NEW,ESTABLISHED -j ACCEPT", false},
		{"every new connection dropped", "ACCEPT", "-A INPUT -m conntrack --ctstate NEW -j DROP", true},
		{"not TCP", "DROP", "-A INPUT ! -p tcp -j ACCEPT", true},
		{"jump to accept", "DROP", "-A INPUT -j SUB; -A SUB -j ACCEPT", false},
		{"ufw allows by default", "ACCEPT", "-A INPUT -j SUB; -A SUB -m addrtype --dst-type LOCAL -j RETURN; -A SUB -j DROP", false},
		{"ufw denies by default", "DROP", "-A INPUT -j SUB; -A SUB -m addrtype --dst-type LOCAL -j RETURN; -A SUB -j DROP", true},
		{"jump to a missing chain", "DROP", "-A INPUT -j LOG", true},
		{"goto does not come back", "DROP", "-A INPUT -g SUB; -A INPUT -j ACCEPT; -A SUB -p tcp -m tcp --dport 22 -j ACCEPT", true},
	} {
		t.Run("iptables "+test.name, func(t *testing.T) {
			text := "*nat\n-A INPUT -j ACCEPT\nCOMMIT\n*filter\n:INPUT " + test.policy + " [0:0]\n:SUB - [0:0]\n" + strings.ReplaceAll(test.rules, "; ", "\n") + "\nCOMMIT\n"
			if got := parseIPTablesInput(text); got.Drops != test.drops {
				t.Errorf("drops %t, want %t\n%s", got.Drops, test.drops, text)
			}
		})
	}
}
