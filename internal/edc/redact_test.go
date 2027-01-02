package edc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 주소 형식, 앞 글자, 뒤 글자의 모든 조합에서 원래 주소가 남지 않는지 본다. 앞뒤 문장부호를 주소에 묶으면 IPv6가 그대로 나온다.
func TestRedactHidesAddressesBesidePunctuation(t *testing.T) {
	// secret은 출력에 남으면 안 되는 부분이다. zone은 interface 이름이라 가리지 않는다.
	addresses := []struct{ text, secret string }{
		{"192.0.2.10", "192.0.2.10"}, {"10.0.0.1", "10.0.0.1"}, {"255.255.255.255", "255.255.255.255"},
		{"2001:db8::1", "2001:db8"}, {"2001:DB8::A", "2001:DB8"}, {"2001:db8:0:1:2:3:4:5", "2001:db8"}, {"fd00::", "fd00"},
		{"fe80::1%eth0", "fe80"}, {"fe80::1%3", "fe80"}, {"::ffff:192.0.2.1", "192.0.2.1"},
	}
	before := []string{"", " ", "(", "[", "\"", "'", "=", "<", "/", "@", ",", "-", "addr:", "addr: ", "add:", "..."}
	after := []string{"", " ", ".", ". ", "...", ",", ":", ": ", ";", ")", "]", "\"", "'", "/", "/64", "?", "!", ">", "]:443", ":443", "\n"}
	for _, address := range addresses {
		for _, left := range before {
			for _, right := range after {
				input := left + address.text + right
				output := redactIPAddresses(input)
				if strings.Contains(output, address.secret) || !strings.Contains(output, "<ip:") {
					t.Errorf("%q became %q", input, output)
				}
				if again := redactIPAddresses(output); again != output {
					t.Errorf("%q changed again to %q", output, again)
				}
			}
		}
	}
	if redactIPAddresses("2001:db8::1.") != redactIPAddresses("2001:DB8:0::1")+"." {
		t.Error("one address got two tokens")
	}
}

func TestRedactKeepsTextThatIsNotAnAddress(t *testing.T) {
	sum := sha256.Sum256([]byte("certificate"))
	fingerprint := strings.ToUpper(strings.ReplaceAll(fmt.Sprintf("% x", sum), " ", ":"))
	for _, text := range []string{"aa:bb:cc:dd:ee:ff", "12:30:45", "2027-01-02T12:30:45.5Z", "v1.2.3", "a:b", "999.1.1.1", "db:443", fingerprint} {
		if got := redactIPAddresses(text); got != text {
			t.Errorf("%q became %q", text, got)
		}
	}
}

func TestRedactTokenHelper(t *testing.T) {
	if os.Getenv("EDC_REDACT_TOKEN") == "" {
		t.Skip("helper process for TestRedactTokensCannotBeComputedFromAnAddress")
	}
	fmt.Println("token " + token("ip", "10.0.0.1"))
}

// token을 주소만으로 만들면 모든 IPv4 주소를 대입해 되돌릴 수 있다.
func TestRedactTokensCannotBeComputedFromAnAddress(t *testing.T) {
	here := token("ip", "10.0.0.1")
	if here != token("ip", "10.0.0.1") || here == token("ip", "10.0.0.2") {
		t.Fatal("a token must name one address within a run")
	}
	sum := sha256.Sum256([]byte("10.0.0.1"))
	if strings.Contains(here, hex.EncodeToString(sum[:4])) {
		t.Fatal("the token is a plain hash of the address")
	}
	command := exec.Command(os.Args[0], "-test.run=^TestRedactTokenHelper$", "-test.v")
	command.Env = append(os.Environ(), "EDC_REDACT_TOKEN=1")
	output, err := command.Output()
	if err != nil || !strings.Contains(string(output), "token <ip:") {
		t.Fatalf("helper: %v\n%s", err, output)
	}
	if strings.Contains(string(output), here) {
		t.Fatal("two runs gave the same token")
	}
}

// host 이름이 field 이름이나 JSON 문법과 겹쳐도 주소가 남거나 구조가 바뀌지 않는다.
func TestRedactReportWithAHostNameLikeAField(t *testing.T) {
	started := time.Date(2026, 11, 12, 1, 11, 21, 0, time.UTC)
	for _, host := range []string{"web-01", "summary", "results", "message", "input", "error", "target", "host", "status", "metrics", "ip", "a", "e", "s", "1", "0", "true", "null", ":", "192.0.2.10"} {
		results := []Result{{
			Probe: "x.y", Status: StatusFail, StartedAt: started, DurationMS: 101, Summary: "dial 192.0.2.10:9",
			Metrics: map[string]interface{}{"peer": "192.0.2.10", "count": 11, "nested": map[string]interface{}{"peers": []string{"2001:db8::1"}, "192.0.2.10": true}},
			Error:   &DiagnosticError{Kind: "k", Message: "from 192.0.2.10: refused"}, Warnings: []string{"192.0.2.10"},
			Evidence: []Evidence{{Label: "l", Value: "192.0.2.10"}},
		}}
		target := map[string]interface{}{"input": "192.0.2.10:9"}
		report := Report{SchemaVersion: "1.0", Host: map[string]interface{}{"hostname": host}, Target: target, Results: results}
		redactReport(&report)
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"192.0.2.10", "2001:db8"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("host %q leaves %s in %s", host, secret, data)
			}
		}
		got := report.Results[0]
		if report.SchemaVersion != "1.0" || got.Status != StatusFail || !got.StartedAt.Equal(started) || got.DurationMS != 101 || got.Metrics["count"] != float64(11) || got.Metrics["peer"] == nil || got.Error == nil {
			t.Errorf("host %q changed the structure: %s", host, data)
		}
		if name, _ := report.Host["hostname"].(string); name == host || !strings.HasPrefix(name, "<") {
			t.Errorf("host %q stays as %q", host, name)
		}
		// 넘긴 slice와 map을 그대로 출력하는 호출자에게도 가린 값이 보여야 한다.
		if strings.Contains(results[0].Summary+fmt.Sprint(target), "192.0.2.10") {
			t.Errorf("host %q: the caller still sees the address", host)
		}
	}
}

func TestRedactReportHidesNamesInMapKeys(t *testing.T) {
	for _, host := range []string{"web-01", "web01", "db"} {
		report := Report{Host: map[string]interface{}{"hostname": host}, Results: []Result{{Metrics: map[string]interface{}{host: 1, host + ".example": 2, "192.0.2.10": 3}}}}
		redactReport(&report)
		for key := range report.Results[0].Metrics {
			if !strings.HasPrefix(key, "<") {
				t.Errorf("key %q", key)
			}
		}
		if len(report.Results[0].Metrics) != 3 {
			t.Errorf("metrics = %v", report.Results[0].Metrics)
		}
	}
}

// JSON으로 만들 수 없는 값이 있으면 가리지 않은 채 내보내지 않는다.
func TestRedactReportDropsValuesItCannotRead(t *testing.T) {
	report := Report{Host: map[string]interface{}{"hostname": "web-01"}, Target: map[string]interface{}{"input": "192.0.2.10"}, Results: []Result{{Probe: "x", Status: StatusWarn, Summary: "192.0.2.10", Metrics: map[string]interface{}{"rate": math.NaN()}}}}
	redactReport(&report)
	if text := fmt.Sprintf("%+v", report); strings.Contains(text, "192.0.2.10") || strings.Contains(text, "web-01") {
		t.Fatalf("leaked: %s", text)
	}
	if got := report.Results[0]; got.Probe != "x" || got.Status != StatusWarn || got.Summary == "" {
		t.Fatalf("result = %+v", got)
	}
}

// 다른 실행에서 가린 두 report는 같은 출발지도 token이 달라, 맞춰 보면 SYN이 오지 않았다는 틀린 판정이 나온다.
func TestReportJoinRefusesTokensFromDifferentRuns(t *testing.T) {
	started := time.Now().UTC()
	client := Report{Results: []Result{joinTestClient(diagnoseVerdictRefused, diagnoseBasisPhases, started)}}
	target := Report{Results: []Result{joinTestTarget(expectVerdictRST, started, []expectSource{joinTestSource("10.8.0.2", expectVerdictRST)})}}
	dir := t.TempDir()
	save := func(name string, report Report, redaction RedactionInfo) string {
		built := buildReport("test", started, nil, report.Results, false)
		built.Run.DurationMS, built.Redaction = 30000, redaction
		path := filepath.Join(dir, name)
		if err := writeJSONOutput(path, built); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, test := range []struct {
		name           string
		client, target RedactionInfo
		want           int
	}{
		{"none", RedactionInfo{}, RedactionInfo{}, 1},
		{"one run", RedactionInfo{Enabled: true, KeyID: "aa"}, RedactionInfo{Enabled: true, KeyID: "aa"}, 1},
		{"before keys", RedactionInfo{Enabled: true}, RedactionInfo{Enabled: true}, 1},
		{"two runs", RedactionInfo{Enabled: true, KeyID: "aa"}, RedactionInfo{Enabled: true, KeyID: "bb"}, 2},
		{"only one redacted", RedactionInfo{Enabled: true, KeyID: "aa"}, RedactionInfo{}, 2},
	} {
		output := filepath.Join(dir, "join.json")
		if code := runReportJoin([]string{"--json", output, save("client.json", client, test.client), save("target.json", target, test.target)}); code != test.want {
			t.Errorf("%s: exit code %d, want %d", test.name, code, test.want)
		}
	}
}

func TestReportDiffSaysWhenTokensDiffer(t *testing.T) {
	first, second := Report{Redaction: RedactionInfo{Enabled: true, KeyID: "aa"}}, Report{Redaction: RedactionInfo{Enabled: true, KeyID: "bb"}}
	if text := reportDiffIdentity(diffReports("a", first, "b", second)); !strings.Contains(text, T("cli.report.redaction_differs")) {
		t.Fatalf("identity = %s", text)
	}
	if text := reportDiffIdentity(diffReports("a", first, "b", first)); strings.Contains(text, T("cli.report.redaction_differs")) {
		t.Fatalf("identity = %s", text)
	}
}
