package edc

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// redactionKey는 이 process만 아는 값이다. IPv4 주소는 43억 개뿐이라 비밀값 없이 만든 token은 모든 주소를 대입해 되돌릴 수
// 있다. 한 실행 안에서는 같은 주소가 같은 token이 되고, 다른 실행의 token과는 맞춰 볼 수 없다.
var redactionKey = sync.OnceValue(func() []byte {
	key := make([]byte, 32)
	rand.Read(key)
	return key
})

func token(kind, value string) string {
	return fmt.Sprintf("<%s:%s>", kind, redactionDigest(kind+"\x00"+value))
}

func redactionDigest(value string) string {
	mac := hmac.New(sha256.New, redactionKey())
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil)[:4])
}

// newRedactionInfo의 KeyID는 두 report의 token을 서로 비교해도 되는지 알려 준다. 키 자체는 드러나지 않는다.
func newRedactionInfo(enabled bool) RedactionInfo {
	if !enabled {
		return RedactionInfo{}
	}
	return RedactionInfo{Enabled: true, KeyID: redactionDigest("key-id")}
}

type redactName struct{ value, label string }

// redactNames는 비어 있지 않은 host 이름과 홈 경로를 가릴 목록으로 만든다.
// listen --unix가 홈 아래의 소켓 경로를 내보내면 그 경로에 계정 이름이 들어간다. 주소만 가리고 경로를 그대로 두면 같은 정보가
// 다른 열로 새어 나간다. 이름만 지우면 root처럼 짧고 흔한 계정에서 관계없는 낱말까지 바뀌므로 홈 경로 전체를 가린다.
func redactNames(hosts ...string) []redactName {
	var names []redactName
	for _, host := range hosts {
		if host != "" {
			names = append(names, redactName{host, "host"})
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		names = append(names, redactName{home, "home"})
	}
	return names
}

// redactReport는 값만 가린다. JSON 문자열을 통째로 바꾸면 host 이름이 summary나 1일 때 field 이름이나 숫자까지 바뀌어, 다시
// 읽은 report에 가리지 않은 값이 남는다.
func redactReport(report *Report) {
	hostname, _ := report.Host["hostname"].(string)
	names := redactNames(hostname)
	data, err := json.Marshal(report)
	var fresh Report
	if err == nil {
		err = json.Unmarshal(data, &fresh)
	}
	if err != nil {
		// NaN처럼 JSON이 담지 못하는 값이 있으면 어떤 값을 가려야 하는지 알 수 없다. 원래 값을 내보내지 않고 실패를 적는다.
		fresh = Report{Results: make([]Result, len(report.Results))}
		for index, result := range report.Results {
			fresh.Results[index] = Result{Probe: result.Probe, Status: result.Status, StartedAt: result.StartedAt, DurationMS: result.DurationMS, Summary: T("redact.failed", err)}
		}
	}
	redactStrings(reflect.ValueOf(&fresh.Target).Elem(), names)
	redactStrings(reflect.ValueOf(&fresh.Host).Elem(), names)
	redactStrings(reflect.ValueOf(&fresh.Results).Elem(), names)
	// 호출한 쪽이 넘긴 map과 slice를 그대로 출력하는 경로가 있으므로 새 값으로 바꿔 끼우지 않고 제자리에 쓴다.
	for _, pair := range [][2]map[string]interface{}{{report.Target, fresh.Target}, {report.Host, fresh.Host}} {
		clear(pair[0])
		maps.Copy(pair[0], pair[1])
	}
	copy(report.Results, fresh.Results)
}

var redactFieldName = regexp.MustCompile(`^[a-z0-9_]+$`)

// redactStrings는 value 안의 string을 모두 가린다. Status처럼 이름이 있는 string type은 정해진 값만 담으므로 두고, 시각도 둔다.
// map의 key가 field 이름처럼 생겼으면 key 전체가 가릴 이름일 때만 가린다. 이름이 e인 host에서 모든 field 이름이 바뀌지 않게 한다.
func redactStrings(value reflect.Value, names []redactName) {
	switch value.Kind() {
	case reflect.String:
		if value.Type() == reflect.TypeFor[string]() {
			value.SetString(redactText(value.String(), names))
		}
	case reflect.Pointer:
		if !value.IsNil() {
			redactStrings(value.Elem(), names)
		}
	case reflect.Interface:
		if !value.IsNil() {
			inner := reflect.New(value.Elem().Type()).Elem()
			inner.Set(value.Elem())
			redactStrings(inner, names)
			value.Set(inner)
		}
	case reflect.Slice, reflect.Array:
		for index := range value.Len() {
			redactStrings(value.Index(index), names)
		}
	case reflect.Struct:
		if value.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for index := range value.NumField() {
			if field := value.Field(index); field.CanSet() {
				redactStrings(field, names)
			}
		}
	case reflect.Map:
		if value.IsNil() {
			return
		}
		redacted := reflect.MakeMapWithSize(value.Type(), value.Len())
		for entries := value.MapRange(); entries.Next(); {
			key := reflect.New(value.Type().Key()).Elem()
			key.Set(entries.Key())
			if key.Kind() != reflect.String || !redactFieldName.MatchString(key.String()) || slices.ContainsFunc(names, func(name redactName) bool { return name.value == key.String() }) {
				redactStrings(key, names)
			}
			element := reflect.New(value.Type().Elem()).Elem()
			element.Set(entries.Value())
			redactStrings(element, names)
			redacted.SetMapIndex(key, element)
		}
		value.Set(redacted)
	}
}

var (
	ipv4Pattern = regexp.MustCompile(`(?:[0-9]{1,3}\.){3}[0-9]{1,3}`)
	// ipv6RunPattern은 IPv6 주소에 쓰이는 글자가 이어진 구간이다. 앞뒤 문장부호와 "addr:"의 콜론도 함께 잡힌다.
	ipv6RunPattern = regexp.MustCompile(`[0-9A-Fa-f:.]*:[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*`)
	tokenPattern   = regexp.MustCompile(`<(?:ip|host|home):[0-9a-f]{8}>`)
)

func redactIPAddresses(value string) string { return redactText(value, nil) }

// redactSpan은 value[start:end]를 output으로 바꾼다.
type redactSpan struct {
	start, end  int
	label, text string
}

// redactText는 주소와 names를 한 번에 찾아 바꾼다. 차례로 바꾸면 host 이름이 1이나 e일 때 주소의 일부나 먼저 만든 token을
// 바꾼다. 구간이 겹치면 합친 구간을 token 하나로 바꿔 어느 쪽도 조각이 남지 않게 한다.
func redactText(value string, names []redactName) string {
	var spans []redactSpan
	for _, at := range tokenPattern.FindAllStringIndex(value, -1) {
		spans = append(spans, redactSpan{start: at[0], end: at[1]})
	}
	for _, at := range ipv4Pattern.FindAllStringIndex(value, -1) {
		if text := value[at[0]:at[1]]; net.ParseIP(text) != nil {
			spans = append(spans, redactSpan{at[0], at[1], "ip", text})
		}
	}
	for _, at := range ipv6RunPattern.FindAllStringIndex(value, -1) {
		if start, end, text, ok := findIPv6(value[at[0]:at[1]]); ok {
			spans = append(spans, redactSpan{at[0] + start, at[0] + end, "ip", text})
		}
	}
	for _, name := range names {
		for from := 0; ; {
			index := strings.Index(value[from:], name.value)
			if index < 0 {
				break
			}
			start := from + index
			from = start + len(name.value)
			spans = append(spans, redactSpan{start, from, name.label, name.value})
		}
	}
	if len(spans) == 0 {
		return value
	}
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	var output strings.Builder
	written := 0
	for index := 0; index < len(spans); {
		merged := spans[index]
		for index++; index < len(spans) && spans[index].start < merged.end; index++ {
			if spans[index].end > merged.end {
				merged.end = spans[index].end
				merged.text = value[merged.start:merged.end]
				if merged.label == "" {
					merged.label = spans[index].label
				}
			}
		}
		output.WriteString(value[written:merged.start])
		if merged.label == "" {
			output.WriteString(value[merged.start:merged.end])
		} else {
			output.WriteString(token(merged.label, merged.text))
		}
		written = merged.end
	}
	output.WriteString(value[written:])
	return output.String()
}

// findIPv6은 run에서 주소의 위치와 표기를 통일한 주소를 찾는다. 앞뒤의 문장부호를 하나씩 떼며 본다. 그래도 주소가 아니면
// "add:2001:db8::1"의 이름이나 "2001:db8::1:443"의 port가 붙은 것일 수 있어 첫 묶음이나 끝 묶음을 빼고 본다. 인증서 지문처럼 긴
// 16진수 목록의 일부를 주소로 보지 않도록, "::"가 있거나 묶음이 아홉 개나 열 개일 때만 그렇게 한다.
func findIPv6(run string) (start, end int, text string, ok bool) {
	lead := len(run) - len(strings.TrimLeft(run, ":."))
	trail := len(run) - len(strings.TrimRight(run, ":."))
	find := func(parse func(string) (string, bool)) bool {
		for right := 0; right <= trail; right++ {
			for left := 0; left <= lead && left < len(run)-right; left++ {
				if text, ok = parse(run[left : len(run)-right]); ok {
					start, end = left, len(run)-right
					return true
				}
			}
		}
		return false
	}
	if find(parseIPv6) {
		return start, end, text, true
	}
	find(func(part string) (string, bool) {
		first, last, colons := strings.Index(part, ":"), strings.LastIndex(part, ":"), strings.Count(part, ":")
		if colons < 2 || !strings.Contains(part, "::") && colons != 8 && colons != 9 {
			return "", false
		}
		for _, inner := range []string{part[first+1:], part[:last], part[first+1 : last]} {
			if text, ok := parseIPv6(inner); ok {
				return text, true
			}
		}
		return "", false
	})
	return start, end, text, ok
}

func parseIPv6(text string) (string, bool) {
	if !strings.Contains(text, ":") {
		return "", false
	}
	address, err := netip.ParseAddr(text)
	return address.String(), err == nil
}
