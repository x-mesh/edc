package edc

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestRedactDomain은 주소 형식, 앞 글자, 뒤 글자의 모든 조합에서 원래 주소가 남지 않는지 본다.
func TestRedactDomain(t *testing.T) {
	// secrets는 출력에 남으면 안 되는 부분이다. zone은 interface 이름이라 가리지 않아도 된다.
	addresses := []struct {
		text    string
		secrets []string
	}{
		{"192.0.2.10", []string{"192.0.2.10"}},
		{"10.0.0.1", []string{"10.0.0.1"}},
		{"255.255.255.255", []string{"255.255.255.255"}},
		{"2001:db8::1", []string{"2001:db8::1"}},
		{"2001:DB8::A", []string{"2001:DB8::A"}},
		{"2001:db8:0:1:2:3:4:5", []string{"2001:db8:0:1:2:3:4:5"}},
		{"fd00::", []string{"fd00::"}},
		{"fe80::1%eth0", []string{"fe80::1"}},
		{"fe80::1%3", []string{"fe80::1"}},
		{"::ffff:192.0.2.1", []string{"192.0.2.1"}},
	}
	before := []string{"", " ", "(", "[", "\"", "'", "=", "<", "/", "@", ",", "-", "addr:", "addr: "}
	after := []string{"", " ", ".", ". ", "...", ",", ":", ": ", ";", ")", "]", "\"", "'", "/", "/64", "?", "!", ">", "]:443", "\n"}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	var first any
	failures := map[string]int{}
	for _, address := range addresses {
		for _, left := range before {
			for _, right := range after {
				input := left + address.text + right
				encoder.Encode(map[string]any{"case": []string{address.text, left, right}})
				output := redactIPAddresses(input)
				for _, secret := range address.secrets {
					if strings.Contains(output, secret) {
						failures[fmt.Sprintf("%s left=%q right=%q", address.text, left, right)]++
						if first == nil {
							first = map[string]string{"input": input, "output": output}
						}
						break
					}
				}
			}
		}
	}
	encoder.Encode(map[string]any{"counterexample": first})
	if path := os.Getenv("REDACT_DOMAIN_FAILURES"); path != "" {
		data, _ := json.Marshal(failures)
		os.WriteFile(path, data, 0o600)
	}
	if first != nil {
		t.Errorf("%d of %d inputs keep an address", len(failures), len(addresses)*len(before)*len(after))
	}
}
