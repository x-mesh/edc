package edc

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// ctrMountsFixtureJSON은 docker inspect가 주는 모양의 응답이다. bind, 이름 있는 volume, tmpfs, docker socket이 섞여 있고,
// compose가 만든 container의 label을 가진다.
const ctrMountsFixtureJSON = `{
  "Id": "0123456789abcdef0123456789abcdef", "Name": "/shop-api-1", "Image": "sha256:aaaa",
  "State": {"Status": "running", "Pid": 100, "StartedAt": "2026-10-12T10:30:00Z", "FinishedAt": "0001-01-01T00:00:00Z"},
  "Config": {"Image": "shop/api:1", "Labels": {
    "com.docker.compose.project": "shop", "com.docker.compose.service": "api",
    "com.docker.compose.project.working_dir": "/srv/shop",
    "com.docker.compose.project.config_files": "/srv/shop/compose.yaml, /srv/shop/compose.prod.yaml",
    "com.docker.compose.container-number": "1", "com.docker.compose.oneoff": "False", "com.docker.compose.version": "2.29.7"}},
  "HostConfig": {"Tmpfs": {"/run": "size=64m", "/tmp": "rw"}},
  "Mounts": [
    {"Type": "volume", "Name": "shop_data", "Source": "/var/lib/docker/volumes/shop_data/_data", "Destination": "/data", "Driver": "local", "Mode": "z", "RW": true, "Propagation": ""},
    {"Type": "bind", "Source": "/srv/shop/config", "Destination": "/etc/shop", "Mode": "ro", "RW": false, "Propagation": "rprivate"},
    {"Type": "bind", "Source": "/var/run/docker.sock", "Destination": "/var/run/docker.sock", "Mode": "", "RW": true, "Propagation": "rprivate"},
    {"Type": "tmpfs", "Destination": "/tmp", "Mode": "", "RW": true}
  ]
}`

func ctrMountsFixture(t *testing.T) ctrInspect {
	t.Helper()
	var value ctrAPIInspect
	if err := json.Unmarshal([]byte(ctrMountsFixtureJSON), &value); err != nil {
		t.Fatal(err)
	}
	inspect, err := ctrInspectValue(value)
	if err != nil {
		t.Fatal(err)
	}
	return inspect
}

func TestCtrInspectReadsMountsInContainerPathOrder(t *testing.T) {
	inspect := ctrMountsFixture(t)
	var destinations []string
	for _, mount := range inspect.Mounts {
		destinations = append(destinations, mount.Destination)
	}
	// /tmp는 Mounts와 HostConfig.Tmpfs에 모두 있어도 한 번만 나오고, /run은 Tmpfs에서만 와서 보태진다.
	if got := strings.Join(destinations, " "); got != "/data /etc/shop /run /tmp /var/run/docker.sock" {
		t.Fatalf("mounts: %s", got)
	}
	byDestination := map[string]ctrMount{}
	for _, mount := range inspect.Mounts {
		byDestination[mount.Destination] = mount
	}
	if mount := byDestination["/data"]; mount.Type != "volume" || mount.Name != "shop_data" || mount.Source != "/var/lib/docker/volumes/shop_data/_data" || !mount.ReadWrite {
		t.Errorf("volume: %+v", mount)
	}
	if mount := byDestination["/etc/shop"]; mount.Type != "bind" || mount.ReadWrite || mount.Source != "/srv/shop/config" {
		t.Errorf("read-only bind: %+v", mount)
	}
	if mount := byDestination["/run"]; mount.Type != "tmpfs" || mount.Mode != "size=64m" || !mount.ReadWrite {
		t.Errorf("tmpfs from HostConfig: %+v", mount)
	}
}

func TestCtrInspectReadsComposeLabels(t *testing.T) {
	compose := ctrMountsFixture(t).Compose
	if compose == nil || compose.Project != "shop" || compose.Service != "api" || compose.WorkingDir != "/srv/shop" || compose.Number != "1" || compose.Version != "2.29.7" || compose.OneOff {
		t.Fatalf("compose: %+v", compose)
	}
	if got := strings.Join(compose.ConfigFiles, "|"); got != "/srv/shop/compose.yaml|/srv/shop/compose.prod.yaml" {
		t.Fatalf("config files: %q", got)
	}
	// compose가 만들지 않은 container와 label이 아예 없는 container는 nil이다.
	if ctrComposeValue(map[string]string{"app": "x"}) != nil || ctrComposeValue(nil) != nil {
		t.Fatal("a container without a compose project label has compose data")
	}
	if oneOff := ctrComposeValue(map[string]string{"com.docker.compose.project": "p", "com.docker.compose.oneoff": "True"}); !oneOff.OneOff || len(oneOff.ConfigFiles) != 0 {
		t.Fatalf("one-off run: %+v", oneOff)
	}
}

func ctrMountsFactsFor(t *testing.T, inspect ctrInspect) ctrFacts {
	t.Helper()
	facts := collectCtrFacts(context.Background(), "web", ctrTestSources(ctrInspectLine("running", 0, false, 0, ""), nil))
	facts.Inspect.Mounts, facts.Inspect.Compose = inspect.Mounts, inspect.Compose
	return facts
}

func TestCtrMountsResult(t *testing.T) {
	result := ctrMountsResult(ctrMountsFactsFor(t, ctrMountsFixture(t)))
	if result.Probe != "ctr.mounts" || result.Status != StatusPass || result.Summary != "mounts: 5 (2 bind, 1 volume, 2 tmpfs)" {
		t.Fatalf("result: %s %s %q", result.Probe, result.Status, result.Summary)
	}
	if len(result.Evidence) != 1 {
		t.Fatalf("evidence: %+v", result.Evidence)
	}
	lines := strings.Split(result.Evidence[0].Value, "\n")
	for index, want := range []string{
		"shop_data (/var/lib/docker/volumes/shop_data/_data) → /data · volume · rw",
		"/srv/shop/config → /etc/shop · bind · ro",
		"tmpfs → /run · tmpfs · rw · size=64m",
		"tmpfs → /tmp · tmpfs · rw",
		"/var/run/docker.sock → /var/run/docker.sock · bind · rw · can control Docker on this host",
	} {
		if index >= len(lines) || lines[index] != want {
			t.Errorf("line %d: got %q, want %q", index, lines[min(index, len(lines)-1)], want)
		}
	}
	// docker socket은 표시만 하고 상태는 바꾸지 않는다.
	if len(result.Warnings) != 0 || result.Metrics["docker_socket"] != true || result.Metrics["mount_count"] != 5 {
		t.Errorf("metrics %v warnings %v", result.Metrics, result.Warnings)
	}
	if _, err := json.Marshal(result.Metrics); err != nil {
		t.Errorf("metrics are not JSON: %v", err)
	}
}

func TestCtrMountsResultWithoutMountsOrSocket(t *testing.T) {
	empty := ctrMountsResult(ctrMountsFactsFor(t, ctrInspect{}))
	if empty.Status != StatusPass || empty.Summary != "no mounts" || len(empty.Evidence) != 0 || empty.Metrics["mount_count"] != 0 {
		t.Fatalf("empty: %+v", empty)
	}
	plain := ctrMountsResult(ctrMountsFactsFor(t, ctrInspect{Mounts: []ctrMount{
		{Type: "bind", Source: "/srv/app", Destination: "/app", ReadWrite: true, Propagation: "rshared"},
		{Type: "volume", Name: "ext", Source: "/mnt/ext", Destination: "/ext", Driver: "nfs"},
	}}))
	if _, ok := plain.Metrics["docker_socket"]; ok || strings.Contains(plain.Evidence[0].Value, "can control Docker") {
		t.Fatalf("a mount that is not the docker socket is marked: %+v", plain)
	}
	for _, want := range []string{"/srv/app → /app · bind · rw · rshared", "ext (/mnt/ext) → /ext · volume · ro · driver nfs"} {
		if !strings.Contains(plain.Evidence[0].Value, want) {
			t.Errorf("missing %q in %q", want, plain.Evidence[0].Value)
		}
	}
}

func TestCtrComposeResult(t *testing.T) {
	result := ctrComposeResult(ctrMountsFactsFor(t, ctrMountsFixture(t)))
	if result.Probe != "ctr.compose" || result.Status != StatusPass || result.Summary != "compose project shop · service api #1" {
		t.Fatalf("result: %s %s %q", result.Probe, result.Status, result.Summary)
	}
	labels := map[string]string{}
	for _, evidence := range result.Evidence {
		labels[evidence.Label] = evidence.Value
	}
	if labels["compose directory"] != "/srv/shop" || labels["compose files"] != "/srv/shop/compose.yaml\n/srv/shop/compose.prod.yaml" || labels["compose version"] != "2.29.7" {
		t.Fatalf("evidence: %v", labels)
	}
	if result.Metrics["working_dir"] != "/srv/shop" || result.Metrics["project"] != "shop" || result.Metrics["one_off"] != false {
		t.Fatalf("metrics: %v", result.Metrics)
	}
	oneOff := ctrMountsFactsFor(t, ctrInspect{Compose: &ctrCompose{Project: "shop", Service: "api", OneOff: true}})
	if summary := ctrComposeResult(oneOff).Summary; summary != "compose project shop · service api · one-off run" {
		t.Fatalf("one-off summary: %q", summary)
	}
}

// compose 항목은 compose가 만든 container에만 나온다. 마운트 항목은 늘 나온다.
func TestEvaluateCtrShowsComposeOnlyForComposeContainers(t *testing.T) {
	facts := ctrMountsFactsFor(t, ctrMountsFixture(t))
	if results := evaluateCtr(facts); len(results) != 10 || results[8].Probe != "ctr.mounts" || results[9].Probe != "ctr.compose" {
		t.Fatalf("compose container: %d results", len(results))
	}
	facts.Inspect.Compose = nil
	if results := evaluateCtr(facts); len(results) != 9 || results[8].Probe != "ctr.mounts" {
		t.Fatalf("plain container: %d results", len(results))
	}
}

// 옛 docker는 --tmpfs 경로를 HostConfig.Tmpfs에만 적는다. 옵션에 ro가 있으면 읽기 전용이다.
func TestCtrInspectReadsReadOnlyTmpfsFromHostConfig(t *testing.T) {
	var value ctrAPIInspect
	value.HostConfig.Tmpfs = map[string]string{"/cache": "ro,size=8m", "/run": "size=64m,noexec", "/srv": "rw"}
	access := map[string]bool{}
	for _, mount := range ctrMountsValue(value) {
		access[mount.Destination] = mount.ReadWrite
	}
	if access["/cache"] || !access["/run"] || !access["/srv"] || len(access) != 3 {
		t.Fatalf("read-write by path: %v", access)
	}
}
