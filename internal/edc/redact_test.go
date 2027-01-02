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
	"slices"
	"strings"
	"testing"
	"time"
)

// 주소 형식, 앞 글자, 뒤 글자의 모든 조합에서 원래 주소가 남지 않는지 본다. 앞뒤 문장부호를 주소에 묶으면 IPv6가 그대로 나온다.
func TestRedactHidesAddressesBesidePunctuation(t *testing.T) {
	// zone은 interface 이름이라 가리지 않고 token 뒤에 남는다.
	addresses := []struct{ text, zone string }{
		{"192.0.2.10", ""}, {"10.0.0.1", ""}, {"255.255.255.255", ""},
		{"2001:db8::1", ""}, {"2001:DB8::A", ""}, {"2001:db8:0:1:2:3:4:5", ""}, {"fd00::", ""},
		{"fe80::1%eth0", "%eth0"}, {"fe80::1%3", "%3"}, {"::ffff:192.0.2.1", ""},
	}
	before := []string{"", " ", "(", "[", "\"", "'", "=", "<", "/", "@", ",", "-", "addr:", "addr: ", "add:", "..."}
	after := []string{"", " ", ".", ". ", "...", ",", ":", ": ", ";", ")", "]", "\"", "'", "/", "/64", "?", "!", ">", "]:443", ":443", "\n"}
	for _, address := range addresses {
		for _, left := range before {
			for _, right := range after {
				input := left + address.text + right
				output := redactIPAddresses(input)
				// token을 뺀 나머지는 앞뒤 글자와 zone이어야 한다. 그래야 주소의 어느 조각도 남지 않는다. "add:"와 ":443"은 주소의
				// 한 묶음으로도 읽히므로 token에 들어가도 된다.
				around := tokenPattern.ReplaceAllString(output, "|")
				want := []string{left + "|" + address.zone + right}
				if left == "add:" {
					want = append(want, "|"+address.zone+right)
				}
				if right == ":443" {
					want = append(want, left+"|")
				}
				if left == "add:" && right == ":443" {
					want = append(want, "|")
				}
				if !slices.Contains(want, around) {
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

// "src:"의 c처럼 이름표의 끝 글자가 16진수면 주소의 첫 묶음으로도 읽힌다. 그래도 같은 주소는 같은 token이 되어야 한다.
func TestRedactGivesOneTokenBehindALabel(t *testing.T) {
	for _, address := range []string{"2001:db8::1", "fd00::", "::1", "2001:db8:0:1:2:3:4:5"} {
		alone := redactIPAddresses(address)
		for _, test := range []struct{ label, want string }{
			{"addr:", "addr:"},
			// 주소가 낱말에 붙어 쓰인 것일 수 있어 16진수로 읽히는 끝 글자도 따로 가린다.
			{"src:", "sr" + token("ip", "c")}, {"iface:", "i" + token("ip", "face")}, {"SRC:", "SR" + token("ip", "c")},
			{"eth0:", "eth" + token("ip", "0")}, {"host12:", "host" + token("ip", "12")},
		} {
			for _, after := range []string{"", ".", " ", ","} {
				if got := redactIPAddresses(test.label + address + after); got != test.want+alone+after {
					t.Errorf("%q became %q, want %q", test.label+address+after, got, test.want+alone+after)
				}
			}
		}
	}
	// 이름표인지 주소의 첫 묶음인지 알 수 없을 때 token은 달라도 되지만, 주소의 조각이 남으면 안 된다.
	// 첫 묶음을 빼면 주소가 아닐 때는 전체가 주소이므로 token이 하나다.
	for glued, want := range map[string]string{"x2001:db8::1": "x||", "v2001:db8:0:1:2:3:4:5": "v|", "xdead:beef::1": "x||", "xfdab:cd::1": "x||"} {
		if got := tokenPattern.ReplaceAllString(redactIPAddresses(glued), "|"); got != want {
			t.Errorf("%q became %q, want %q", glued, got, want)
		}
	}
}

// 낱말에 붙은 주소는 첫 묶음만 달라도 다른 주소다. 가린 뒤에 같아지면 두 출발지를 하나로 오인한다.
func TestRedactKeepsGluedAddressesApart(t *testing.T) {
	groups := []string{"1", "c", "aaaa", "bbbb", "2001", "fd00"}
	rests := []string{"::1", ":db8::1", ":2001:db8::1", ":db8:0:1:2:3:4:5", ":db8::"}
	for _, after := range []string{"", ".", ",", " "} {
		from := map[string]string{}
		for _, group := range groups {
			for _, rest := range rests {
				input := "x" + group + rest + after
				output := redactIPAddresses(input)
				if other, ok := from[output]; ok {
					t.Errorf("%q and %q both became %q", other, input, output)
				}
				from[output] = input
				if around := tokenPattern.ReplaceAllString(output, "|"); around != "x||"+after && around != "x|"+after {
					t.Errorf("%q became %q", input, output)
				}
				padded := "x" + strings.Repeat("0", 4-len(group)) + strings.ToUpper(group) + rest + after
				if got := redactIPAddresses(padded); got != output {
					t.Errorf("%q became %q, but %q became %q", padded, got, input, output)
				}
			}
		}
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
	for _, host := range []string{"web-01", "summary", "results", "message", "input", "error", "target", "host", "status", "metrics", "ip", "peer", "count", "hostname", "a", "e", "s", "1", "0", "true", "null", ":", "192.0.2.10"} {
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
		if report.SchemaVersion != "1.0" || got.Status != StatusFail || !got.StartedAt.Equal(started) || got.DurationMS != 101 || got.Metrics["count"] != float64(11) || got.Metrics["peer"] == nil || got.Probe != "x.y" || report.Target["input"] == nil || report.Host["hostname"] == nil || got.Error == nil {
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
	for _, host := range []string{"web-01", "web01"} {
		report := Report{Host: map[string]interface{}{"hostname": host}, Results: []Result{{Metrics: map[string]interface{}{"/srv/" + host: 1, host + ".example": 2, "192.0.2.10": 3}}}}
		redactReport(&report)
		for key := range report.Results[0].Metrics {
			if strings.Contains(key, host) || !strings.Contains(key, "<") {
				t.Errorf("key %q", key)
			}
		}
		if len(report.Results[0].Metrics) != 3 {
			t.Errorf("metrics = %v", report.Results[0].Metrics)
		}
	}
}

func TestRedactNamesInProbesAndWords(t *testing.T) {
	for _, test := range []struct{ host, probe, want string }{
		{"tcp", "tcp.diagnose", "tcp.diagnose"},
		{"e", "remote.e.update", "remote.|.update"},
		{"web-01", "remote.web-01.update", "remote.|.update"},
		{"web-01", "du.scan:/srv/web-01", "du.scan:/srv/|"},
		{"x", "remote.192.0.2.10.update", "remote.|.update"},
	} {
		if got := tokenPattern.ReplaceAllString(redactProbe(test.probe, []redactName{{test.host, "host"}}), "|"); got != test.want {
			t.Errorf("host %q: probe %q became %q", test.host, test.probe, got)
		}
	}
	for _, test := range []struct{ host, text, want string }{
		{"e", "refused by e, e.example", "refused by |, |.example"},
		{"db", "db_size db-2 mydb dbx", "|_size |-2 mydb dbx"},
		{"web01", "web01 myweb01db", "| my|db"},
	} {
		if got := tokenPattern.ReplaceAllString(redactText(test.text, []redactName{{test.host, "host"}}), "|"); got != test.want {
			t.Errorf("host %q: %q became %q, want %q", test.host, test.text, got, test.want)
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

// 값을 버린 결과를 PASS로 두면 빠진 데이터를 정상으로 읽는다. 요약의 수도 바뀐 상태와 맞아야 한다.
func TestRedactReportDoesNotPassWithoutItsValues(t *testing.T) {
	var results []Result
	for _, status := range []Status{StatusPass, StatusWarn, StatusFail, StatusSkip} {
		results = append(results, Result{Probe: "x", Status: status, Metrics: map[string]interface{}{"rate": math.NaN()}})
	}
	report := buildReport("test", time.Now(), nil, results, true)
	if want := (Summary{Warn: 2, Fail: 1, Skip: 1}); report.Summary != want {
		t.Errorf("summary %+v, want %+v", report.Summary, want)
	}
	for index, want := range []Status{StatusWarn, StatusWarn, StatusFail, StatusSkip} {
		if got := report.Results[index].Status; got != want {
			t.Errorf("result %d is %s, want %s", index, got, want)
		}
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

// 한 실행에서 가린 두 report는 가리지 않은 report와 같은 판정이 나온다. host 이름이 진단 이름과 겹쳐도 같다.
func TestReportJoinReadsReportsRedactedInOneRun(t *testing.T) {
	started := time.Now().UTC()
	for _, host := range []string{"web-01", "tcp", "e", "diagnose", "sources", "1"} {
		dir := t.TempDir()
		join := func(redact bool) reportJoin {
			var paths []string
			for index, result := range []Result{joinTestClient(diagnoseVerdictRefused, diagnoseBasisPhases, started), joinTestTarget(expectVerdictRST, started, []expectSource{joinTestSource("10.8.0.2", expectVerdictRST)})} {
				report := buildReport("test", started, nil, []Result{result}, false)
				report.Run.DurationMS, report.Host["hostname"] = 30000, host
				if redact {
					report = redactedReport(report)
				}
				path := filepath.Join(dir, fmt.Sprintf("%d.json", index))
				if err := writeJSONOutput(path, report); err != nil {
					t.Fatal(err)
				}
				if data, _ := os.ReadFile(path); redact && strings.Contains(string(data), "10.8.0.2") {
					t.Errorf("host %q: the saved report keeps the address", host)
				}
				paths = append(paths, path)
			}
			output := filepath.Join(dir, "join.json")
			if code := runReportJoin(append([]string{"--json", output}, paths...)); code != 1 {
				t.Errorf("host %q, redact %v: exit code %d", host, redact, code)
			}
			var joined reportJoin
			data, _ := os.ReadFile(output)
			if err := json.Unmarshal(data, &joined); err != nil {
				t.Fatal(err)
			}
			return joined
		}
		plain, redacted := join(false), join(true)
		if plain.Segment != joinSegmentTargetHost || redacted.Segment != plain.Segment || !redacted.Target.SourceMatched {
			t.Errorf("host %q: segment %q matched %v, want %q", host, redacted.Segment, redacted.Target.SourceMatched, plain.Segment)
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
