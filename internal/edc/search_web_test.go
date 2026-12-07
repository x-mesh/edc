package edc

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func searchWebString(value string) *string { return &value }

func searchWebWithConfig(t *testing.T, config searchConfig) {
	t.Helper()
	restore := activeConfig
	t.Cleanup(func() { activeConfig = restore })
	activeConfig = edcConfig{Defaults: configDefaults{Search: config}}
}

func searchWebRun(t *testing.T, args []string, token string) (int, string, string) {
	t.Helper()
	options, err := parseSearchWebOptions(args, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	var stdout, stderr bytes.Buffer
	code := runSearchWeb(options, &stdout, &stderr, func(name string) string {
		if name == searchMeshTokenEnv {
			return token
		}
		return ""
	}, searchWebClient())
	return code, stdout.String(), stderr.String()
}

func TestSearchWebPrintsDuckDuckGoURLWithoutMesh(t *testing.T) {
	searchWebWithConfig(t, searchConfig{})
	code, stdout, _ := searchWebRun(t, []string{"--web", "nginx 504 / tls"}, "")
	if code != 0 || stdout != "https://duckduckgo.com/?q=nginx+504+%2F+tls\n" {
		t.Fatalf("code = %d, stdout = %q", code, stdout)
	}
	code, stdout, _ = searchWebRun(t, []string{"--web", "--json", "nginx"}, "")
	var output searchWebOutput
	if err := json.Unmarshal([]byte(stdout), &output); err != nil || code != 0 {
		t.Fatalf("code = %d, stdout = %q, err = %v", code, stdout, err)
	}
	if output.Method != "duckduckgo" || output.URL != "https://duckduckgo.com/?q=nginx" || output.Results == nil || len(output.Results) != 0 || !strings.Contains(stdout, `"results":[]`) {
		t.Fatalf("output = %+v", output)
	}
}

func TestSearchWebQueriesTavilyThroughMesh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPost || r.URL.Path != "/tavily/search" || r.Header.Get("Authorization") != "Bearer secret-token" || body["query"] != "nginx 504" || body["max_results"] != float64(3) || body["chunks_per_source"] != float64(1) || body["language"] != "en" {
			t.Errorf("request = %s %s %q %v", r.Method, r.URL.Path, r.Header.Get("Authorization"), body)
		}
		_, _ = w.Write([]byte(`{"query":"nginx 504","answer":null,"images":[],"results":[{"title":"504 Gateway Timeout","url":"https://example.com/a","content":"upstream\ntimed   out","score":0.9},{"title":"","url":"https://example.com/b","content":""}],"response_time":1.2}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL + "/"), Language: searchWebString("en")})
	code, stdout, stderr := searchWebRun(t, []string{"--web", "-m", "3", "nginx 504"}, "secret-token")
	want := "504 Gateway Timeout\n  https://example.com/a\n  upstream timed out\n\nhttps://example.com/b\n  https://example.com/b\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	code, stdout, _ = searchWebRun(t, []string{"--web", "-m", "3", "--json", "nginx 504"}, "secret-token")
	var output searchWebOutput
	if err := json.Unmarshal([]byte(stdout), &output); err != nil || code != 0 {
		t.Fatalf("code = %d, stdout = %q, err = %v", code, stdout, err)
	}
	if output.Method != "search-mesh" || output.Provider != "tavily" || output.URL != "" || len(output.Results) != 2 || output.Results[0].Snippet != "upstream timed out" {
		t.Fatalf("output = %+v", output)
	}
}

func TestSearchWebQueriesExaHighlights(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query      string `json:"query"`
			NumResults int    `json:"numResults"`
			Contents   struct {
				Highlights struct {
					MaxCharacters int `json:"maxCharacters"`
				} `json:"highlights"`
			} `json:"contents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/exa/search" || body.Query != "go race" || body.NumResults != 30 || body.Contents.Highlights.MaxCharacters != searchExaHighlightChars {
			t.Errorf("request = %s %+v", r.URL.Path, body)
		}
		_, _ = w.Write([]byte(`{"requestId":"r","results":[{"title":"Data races","url":"https://go.dev/r","highlights":["one","two"]}]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL), MeshProvider: searchWebString("exa")})
	code, stdout, _ := searchWebRun(t, []string{"--web", "--limit", "30", "go race"}, "token")
	if code != 0 || stdout != "Data races\n  https://go.dev/r\n  one … two\n" {
		t.Fatalf("code = %d, stdout = %q", code, stdout)
	}
}

func TestSearchWebMeshFailuresAreVisible(t *testing.T) {
	var calls int
	responses := map[string]struct {
		status int
		body   string
	}{
		"unauthorized": {http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"missing or invalid gateway token"}}`},
		"exhausted":    {http.StatusServiceUnavailable, `{"error":{"code":"all_accounts_exhausted","provider":"tavily","retry_after":"2027-01-01T00:00:00Z"}}`},
		"upstream":     {http.StatusUnauthorized, `{"detail":{"error":"Unauthorized: missing or invalid API key."}}`},
		"broken":       {http.StatusOK, `{"answer":"x"}`},
		"empty":        {http.StatusOK, `{"results":[]}`},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		response := responses[body["query"].(string)]
		w.WriteHeader(response.status)
		_, _ = w.Write([]byte(response.body))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL)})

	code, stdout, stderr := searchWebRun(t, []string{"--web", "unauthorized"}, "")
	if code != 2 || stdout != "" || !strings.Contains(stderr, searchMeshTokenEnv) || calls != 0 {
		t.Fatalf("missing token: code = %d, stdout = %q, stderr = %q, calls = %d", code, stdout, stderr, calls)
	}
	code, _, stderr = searchWebRun(t, []string{"--web", "-m", "21", "unauthorized"}, "secret-token")
	if code != 2 || !strings.Contains(stderr, "20") || calls != 0 {
		t.Fatalf("tavily limit: code = %d, stderr = %q, calls = %d", code, stderr, calls)
	}
	for query, want := range map[string]string{
		"unauthorized": searchMeshTokenEnv,
		"exhausted":    "2027-01-01T00:00:00Z",
		"upstream":     "Unauthorized: missing or invalid API key.",
		"broken":       "no results field",
	} {
		code, stdout, stderr := searchWebRun(t, []string{"--web", query}, "secret-token")
		if code != 2 || stdout != "" || !strings.Contains(stderr, want) || strings.Contains(stderr, "secret-token") || strings.Contains(stderr, "duckduckgo") {
			t.Errorf("%s: code = %d, stdout = %q, stderr = %q", query, code, stdout, stderr)
		}
	}
	if code, stdout, _ := searchWebRun(t, []string{"--web", "empty"}, "secret-token"); code != 1 || stdout != "" {
		t.Fatalf("empty: code = %d, stdout = %q", code, stdout)
	}
}

func TestSearchWebRefusesTokenForUnsafeConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("request sent to %s", r.URL.Path)
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL)})
	activeConfig.commandSafety = errors.New("config.toml is writable by others")
	code, stdout, stderr := searchWebRun(t, []string{"--web", "q"}, "secret-token")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "writable by others") || strings.Contains(stderr, "secret-token") {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestSearchWebKeepsMeshBasePath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mesh/tavily/search" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL + "/mesh/")})
	if code, _, stderr := searchWebRun(t, []string{"--web", "q"}, "token"); code != 1 {
		t.Fatalf("code = %d, stderr = %q", code, stderr)
	}
}

func TestSearchWebTokenFromEnvironmentThenConfig(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL), MeshToken: searchWebString("config-token")})
	if code, _, stderr := searchWebRun(t, []string{"--web", "q"}, ""); code != 1 || got != "Bearer config-token" {
		t.Fatalf("config token: code = %d, auth = %q, stderr = %q", code, got, stderr)
	}
	if code, _, stderr := searchWebRun(t, []string{"--web", "q"}, "env-token"); code != 1 || got != "Bearer env-token" {
		t.Fatalf("env token: code = %d, auth = %q, stderr = %q", code, got, stderr)
	}
	if err := searchMeshStatusError(http.StatusUnauthorized, "tavily", "defaults.search.mesh_token", []byte(`{"error":{"code":"unauthorized"}}`)); err == nil || !strings.Contains(err.Error(), "defaults.search.mesh_token") {
		t.Fatalf("err = %v", err)
	}
}

func TestSetupHidesSearchMeshToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	var stdout, stderr bytes.Buffer
	if code := runSetupSet([]string{"search.mesh_token", "secret-token"}, &stdout, &stderr, path); code != 0 {
		t.Fatalf("set: code = %d, stderr = %q", code, stderr.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "secret-token") {
		t.Fatalf("file = %q, err = %v", data, err)
	}
	stdout.Reset()
	if code := runSetupSet([]string{"search.mesh_token"}, &stdout, &stderr, path); code != 0 || stdout.String() != setupSecretMask+"\n" {
		t.Fatalf("get: code = %d, stdout = %q", code, stdout.String())
	}
	stdout.Reset()
	if code := runSetupList(&stdout, &stderr, path); code != 0 || strings.Contains(stdout.String(), "secret-token") || !strings.Contains(stdout.String(), setupSecretMask) {
		t.Fatalf("list: code = %d, stdout = %q", code, stdout.String())
	}
	config := edcConfig{Defaults: configDefaults{Search: searchConfig{MeshToken: searchWebString("secret-token")}}}
	shown, err := marshalConfigFor(path, setupMaskSecrets(config))
	if err != nil || strings.Contains(string(shown), "secret-token") || !strings.Contains(string(shown), setupSecretMask) || *config.Defaults.Search.MeshToken != "secret-token" {
		t.Fatalf("preview = %q, err = %v, original = %q", shown, err, *config.Defaults.Search.MeshToken)
	}
}

func TestSearchWebSendsEnglishByDefault(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["language"] != "en" {
			t.Errorf("body = %v", body)
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL)})
	if code, _, stderr := searchWebRun(t, []string{"--web", "q"}, "token"); code != 1 {
		t.Fatalf("code = %d, stderr = %q", code, stderr)
	}
}

func TestSearchWebOmitsLanguageWhenEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["language"]; ok {
			t.Errorf("body = %v", body)
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"t","url":"https://example.com","content":"` + strings.Repeat("가", 250) + `"}]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL), Language: searchWebString("")})
	code, stdout, _ := searchWebRun(t, []string{"--web", "q"}, "token")
	if code != 0 || !strings.Contains(stdout, "  "+strings.Repeat("가", searchWebSnippetRunes)+"…\n") {
		t.Fatalf("code = %d, stdout = %q", code, stdout)
	}
	code, stdout, _ = searchWebRun(t, []string{"--web", "--json", "q"}, "token")
	if code != 0 || !strings.Contains(stdout, strings.Repeat("가", 250)) {
		t.Fatalf("json: code = %d, stdout = %q", code, stdout)
	}
}

func TestSearchWebProviderFlagOverridesConfig(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["language"]; ok && r.URL.Path == "/exa/search" {
			t.Errorf("exa body = %v", body)
		}
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL), MeshProvider: searchWebString("tavily"), Language: searchWebString("ko")})
	searchWebRun(t, []string{"--web", "--provider", "exa", "q"}, "token")
	searchWebRun(t, []string{"--web", "q"}, "token")
	activeConfig.Defaults.Search.MeshProvider = searchWebString("exa")
	searchWebRun(t, []string{"--web", "q", "--provider", "tavily"}, "token")
	if want := []string{"/exa/search", "/tavily/search", "/tavily/search"}; !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}

	searchWebWithConfig(t, searchConfig{})
	code, stdout, stderr := searchWebRun(t, []string{"--web", "--provider", "exa", "q"}, "token")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "mesh_url") {
		t.Fatalf("without mesh: code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if _, err := parseSearchWebOptions([]string{"--web", "--provider", "bing", "q"}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted --provider bing")
	}
	if !searchWebRequested([]string{"--provider", "exa", "--web", "q"}) || searchWebRequested([]string{"--provider", "--web", "q"}) {
		t.Fatal("searchWebRequested misread --provider")
	}
	for args, want := range map[string]bool{"--web=true": true, "-web=1": true, "--web=false": false, "--web=no": true} {
		if got := searchWebRequested([]string{args, "q"}); got != want {
			t.Errorf("searchWebRequested(%q) = %v, want %v", args, got, want)
		}
	}
}

func TestSearchWebBothMergesProviders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tavily/search":
			_, _ = w.Write([]byte(`{"results":[{"title":"T1","url":"https://www.example.com/a/","content":"t1"},{"title":"T2","url":"https://t.example/2","content":"t2"},{"title":"T3","url":"https://t.example/3","content":"t3"}]}`))
		case "/exa/search":
			_, _ = w.Write([]byte(`{"results":[{"title":"E1","url":"https://e.example/1","highlights":["e1"]},{"title":"A","url":"https://example.com/a","highlights":["a"]}]}`))
		}
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL)})
	code, stdout, stderr := searchWebRun(t, []string{"--web", "--provider", "both", "--json", "-m", "4", "q"}, "token")
	var output searchWebOutput
	if err := json.Unmarshal([]byte(stdout), &output); err != nil || code != 0 || stderr != "" {
		t.Fatalf("code = %d, stdout = %q, stderr = %q, err = %v", code, stdout, stderr, err)
	}
	var got []string
	for _, result := range output.Results {
		got = append(got, result.Title+":"+strings.Join(result.Providers, "+"))
	}
	if want := []string{"E1:exa", "T1:tavily+exa", "T2:tavily", "T3:tavily"}; output.Provider != "both" || !slices.Equal(got, want) {
		t.Fatalf("provider = %q, got = %q, want %q", output.Provider, got, want)
	}
	code, stdout, _ = searchWebRun(t, []string{"--web", "--provider", "both", "-m", "1", "q"}, "token")
	if code != 0 || stdout != "E1\n  https://e.example/1  (exa)\n  e1\n" {
		t.Fatalf("text: code = %d, stdout = %q", code, stdout)
	}
	if code, _, stderr := searchWebRun(t, []string{"--web", "--provider", "both", "-m", "21", "q"}, "token"); code != 2 || !strings.Contains(stderr, "20") {
		t.Fatalf("limit: code = %d, stderr = %q", code, stderr)
	}
}

func TestSearchWebBothKeepsProvidersPastTheLimit(t *testing.T) {
	lists := [][]searchWebResult{
		{{Title: "A", URL: "https://example.com/a"}},
		{{Title: "B", URL: "https://b.example/"}, {Title: "A2", URL: "https://www.example.com/a/"}},
	}
	merged := searchWebMerge([]string{"exa", "tavily"}, lists, []error{nil, nil}, 2)
	if len(merged) != 2 || !slices.Equal(merged[0].Providers, []string{"exa", "tavily"}) {
		t.Fatalf("merged = %+v", merged)
	}
}

func TestSearchWebLimitsOneProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"1","url":"https://e.example/1"},{"title":"2","url":"https://e.example/2"},{"title":"3","url":"https://e.example/3"}]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL)})
	code, stdout, _ := searchWebRun(t, []string{"--web", "--json", "-m", "2", "q"}, "token")
	var output searchWebOutput
	if err := json.Unmarshal([]byte(stdout), &output); err != nil || code != 0 || len(output.Results) != 2 {
		t.Fatalf("code = %d, stdout = %q, err = %v", code, stdout, err)
	}
}

func TestSearchWebBothReportsOneFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/exa/search" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"all_accounts_exhausted","provider":"exa","retry_after":"2027-01-01T00:00:00Z"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"T1","url":"https://t.example/1","content":"t1"}]}`))
	}))
	defer server.Close()
	searchWebWithConfig(t, searchConfig{MeshURL: searchWebString(server.URL), MeshProvider: searchWebString("both")})
	code, stdout, stderr := searchWebRun(t, []string{"--web", "--json", "q"}, "token")
	var output searchWebOutput
	if err := json.Unmarshal([]byte(stdout), &output); err != nil || code != 2 || !strings.Contains(stderr, "2027-01-01") {
		t.Fatalf("code = %d, stdout = %q, stderr = %q, err = %v", code, stdout, stderr, err)
	}
	if !slices.Equal(output.Failed, []string{"exa"}) || len(output.Results) != 1 || output.Results[0].Title != "T1" {
		t.Fatalf("output = %+v", output)
	}
}

func TestSearchWebRoutingSkipsLocalSearch(t *testing.T) {
	searchWebWithConfig(t, searchConfig{})
	var stdout, stderr bytes.Buffer
	if code := runSearchWithInput([]string{"--web", "index"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 || stdout.String() != "https://duckduckgo.com/?q=index\n" {
		t.Fatalf("index query: code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	for _, args := range [][]string{{"--web", "query", "path"}, {"--web", "--yes", "query"}, {"--web"}, {"--web", "-m", "0", "q"}} {
		stdout.Reset()
		stderr.Reset()
		if code := runSearchWithInput(args, strings.NewReader(""), false, &stdout, &stderr); code != 2 || stdout.Len() != 0 {
			t.Errorf("%q: code = %d, stdout = %q", args, code, stdout.String())
		}
	}
	if searchWebRequested([]string{"--", "--web"}) || searchWebRequested([]string{"-m", "--web", "q"}) || !searchWebRequested([]string{"q", "--web"}) {
		t.Fatal("searchWebRequested misread the arguments")
	}
}

func TestSearchWebConfigValidation(t *testing.T) {
	for _, config := range []searchConfig{{MeshURL: searchWebString("ftp://mesh")}, {MeshURL: searchWebString("http://user:pw@mesh")}, {MeshURL: searchWebString("http://mesh/x?a=b")}, {MeshURL: searchWebString("http://mesh/#f")}, {MeshProvider: searchWebString("bing")}, {Language: searchWebString("English")}} {
		if err := validateConfig(edcConfig{Defaults: configDefaults{Search: config}}); err == nil || !strings.Contains(err.Error(), "defaults.search.") {
			t.Errorf("config %+v: err = %v", config, err)
		}
	}
	if err := validateConfig(edcConfig{Defaults: configDefaults{Search: searchConfig{MeshURL: searchWebString("http://127.0.0.1:8787"), MeshProvider: searchWebString("both")}}}); err != nil {
		t.Fatal(err)
	}
}
