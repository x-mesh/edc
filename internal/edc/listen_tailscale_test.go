package edc

import (
	"strings"
	"testing"
)

const listenServeFixture = `{
 "TCP": {"443": {"HTTPS": true}, "5432": {"TCPForward": "127.0.0.1:5432"}, "8443": {"TCPForward": "unix:/run/app.sock", "TerminateTLS": "box.ts.net"}, "x": {"HTTP": true}},
 "Web": {
  "box.ts.net:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:8080"}, "/api": {"Proxy": "3030"}, "/files": {"Path": "/srv/files"}, "/hi": {"Text": "hi"}}},
  "box:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:8080"}}}
 },
 "AllowFunnel": {"box.ts.net:443": true},
 "Foreground": {"session": {"TCP": {"9000": {"HTTP": true}}, "Web": {"box.ts.net:9000": {"Handlers": {"/": {"Proxy": "https+insecure://localhost"}}}}}},
 "Services": {"svc:db": {}}
}`

func TestParseTailscaleServe(t *testing.T) {
	serves, err := parseTailscaleServe([]byte(listenServeFixture))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, serve := range serves {
		got = append(got, strings.TrimSpace(strings.Join([]string{serve.Kind, serve.Mount, serve.Target, map[bool]string{true: "funnel"}[serve.Funnel]}, " ")))
	}
	want := []string{
		"https / http://127.0.0.1:8080 funnel", "https /api 3030 funnel", "https /files /srv/files funnel", "https /hi text funnel",
		"tcp  127.0.0.1:5432", "tls  unix:/run/app.sock", "http / https+insecure://localhost",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("serves:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if serves, err := parseTailscaleServe([]byte("null")); err != nil || serves != nil {
		t.Fatalf("null = %v %v", serves, err)
	}
	if _, err := parseTailscaleServe([]byte("{")); err == nil {
		t.Fatal("broken JSON parsed")
	}
}

func TestMatchListenServe(t *testing.T) {
	serves, err := parseTailscaleServe([]byte(listenServeFixture))
	if err != nil {
		t.Fatal(err)
	}
	sockets := []listenSocket{
		{Proto: "tcp", Address: "100.83.200.248", Port: 443, Process: "tailscaled"},
		{Proto: "tcp", Address: "fd7a:115c:a1e0::6e3a:2062", Port: 443, Process: "tailscaled"},
		{Proto: "tcp", Address: "192.168.1.5", Port: 443, Process: "nginx"},
		{Proto: "tcp", Address: "127.0.0.1", Port: 8080, Process: "web"},
		{Proto: "tcp", Address: "10.0.0.5", Port: 8080, Process: "other"},
		{Proto: "tcp", Address: "*", Port: 3030, Process: "api"},
		{Proto: "tcp", Address: "::1", Port: 443, Process: "local-tls"},
		{Proto: "tcp", Address: "127.0.0.1", Port: 5432, Process: "postgres"},
		{Proto: "udp", Address: "127.0.0.1", Port: 5432, Process: "udp"},
		{Proto: "unix", Address: "/run/app.sock", Process: "app"},
		{Proto: "tcp", Address: "100.83.200.248", Port: 9000, Process: "tailscaled"},
	}
	matchListenServe(sockets, serves)
	var got []string
	for _, socket := range sockets {
		got = append(got, socket.Process+listenServeLabel(socket))
	}
	want := []string{
		"tailscaled → funnel http://127.0.0.1:8080 +3",
		"tailscaled → funnel http://127.0.0.1:8080 +3",
		"nginx",
		"web ← funnel :443",
		"other",
		"api ← funnel :443",
		"local-tls ← tailnet :9000",
		"postgres ← tailnet :5432",
		"udp",
		"app ← tailnet :8443",
		"tailscaled → serve https+insecure://localhost",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("labels:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if lines := listenServeDetails(sockets[0]); len(lines) != 4 || !strings.Contains(lines[1], ":443 https funnel /api → 3030") {
		t.Fatalf("details = %q", lines)
	}
}

func TestMatchListenServeFunnelPerHost(t *testing.T) {
	serves, err := parseTailscaleServe([]byte(`{
 "TCP": {"443": {"HTTPS": true}},
 "Web": {
  "public.ts.net:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:8080"}}},
  "private.ts.net:443": {"Handlers": {"/": {"Proxy": "http://LOCALHOST:9090"}}}
 },
 "AllowFunnel": {"public.ts.net:443": true, "private.ts.net:443": false}
}`))
	if err != nil {
		t.Fatal(err)
	}
	sockets := []listenSocket{
		{Proto: "tcp", Address: "127.0.0.1", Port: 8080, Process: "public"},
		{Proto: "tcp", Address: "127.0.0.1", Port: 9090, Process: "private"},
	}
	matchListenServe(sockets, serves)
	got := sockets[0].Process + listenServeLabel(sockets[0]) + "|" + sockets[1].Process + listenServeLabel(sockets[1])
	if want := "public ← funnel :443|private ← tailnet :443"; got != want {
		t.Fatalf("labels = %q, want %q", got, want)
	}
}

func TestListenTableShowsServe(t *testing.T) {
	sockets := []listenSocket{
		{Proto: "tcp", Address: "100.83.200.248", Port: 443, Process: "tailscaled", PID: "1", Serve: []listenServe{{Port: 443, Kind: "https", Mount: "/", Target: "http://127.0.0.1:8080"}}},
		{Proto: "tcp", Address: "127.0.0.1", Port: 8080, Process: "web", PID: "2", ServedBy: []listenServe{{Port: 443, Kind: "https", Mount: "/", Target: "http://127.0.0.1:8080"}}},
		{Proto: "tcp", Address: "127.0.0.1", Port: 8081, Process: "web", PID: "2"},
	}
	table := listenTableOf(Result{Metrics: map[string]interface{}{"sockets": sockets}}, false, newTextStyle(false), nil, false)
	for _, want := range []string{"tailscaled (1) → serve http://127.0.0.1:8080", "web (2) ← tailnet :443"} {
		if !strings.Contains(table, want) {
			t.Fatalf("table has no %q:\n%s", want, table)
		}
	}
	if rows := groupListenSockets([]listenSocket{sockets[1], {Proto: "tcp", Address: "127.0.0.1", Port: 8080, Process: "web", PID: "3"}}); len(rows) != 2 {
		t.Fatalf("a served and a plain socket share a row: %+v", rows)
	}
}
