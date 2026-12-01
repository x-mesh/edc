package edc

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTraceMultiProtocols(t *testing.T) {
	for _, test := range []struct {
		value, want, err string
	}{
		{value: "http,postgres", want: "http postgres"},
		{value: "dns,http,redis", want: "dns http redis"},
		{value: "http,tcp", err: "cannot combine tcp"},
		{value: "http,", err: "cannot combine "},
		{value: "http,dns,http", err: "lists http twice"},
		{value: "http,postgres,mysql", err: "not postgres and mysql"},
	} {
		got, err := parseTraceMultiProtocols(test.value)
		if test.err != "" {
			if err == nil || !strings.Contains(err.Error(), test.err) {
				t.Errorf("%s: error = %v, want %q", test.value, err, test.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, strings.Fields(test.want)) {
			t.Errorf("%s: got %v, %v, want %s", test.value, got, err, test.want)
		}
	}
}

func TestRunTraceMultiRejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{
		{"http,udp"},
		{"http,postgres", "--payload"},
		{"http,postgres", "--side", "server"},
		{"http,postgres", "extra"},
		{"http,postgres", "--duration", "61s"},
	} {
		if code := runTrace(args); code != 2 {
			t.Errorf("%v: exit code %d, want 2", args, code)
		}
	}
}

func TestTraceScopeWantsEveryListedProtocol(t *testing.T) {
	scope := traceScope{protocol: "http", protocols: []string{"http", "postgres", "dns"}}
	for _, protocol := range []string{"http", "postgres", "dns"} {
		if !scope.wants(protocol) {
			t.Errorf("wants(%s) = false", protocol)
		}
	}
	if scope.wants("mysql") || scope.databaseProtocol() != "postgres" {
		t.Errorf("wants(mysql) = %t, databaseProtocol = %q", scope.wants("mysql"), scope.databaseProtocol())
	}
	single := traceScope{protocol: "redis"}
	if !single.wants("redis") || single.wants("http") || single.databaseProtocol() != "redis" {
		t.Errorf("single protocol scope: wants(redis) = %t, wants(http) = %t, database = %q", single.wants("redis"), single.wants("http"), single.databaseProtocol())
	}
}
