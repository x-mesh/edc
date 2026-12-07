package edc

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	searchWebUsage     = "edc search --web [--provider tavily|exa|both] [-m N|--limit N] [--json] <query>"
	searchMeshTokenEnv = "SEARCH_MESH_TOKEN"
	// search-mesh는 Tavily·Exa 응답을 그대로 넘긴다. 느린 검색도 기다리되 멈춘 게이트웨이에서 끝없이 기다리지 않을 시간이다.
	searchWebTimeout        = 30 * time.Second
	searchWebMaxBody        = 4 << 20
	searchTavilyMaxResults  = 20
	searchExaHighlightChars = 300
	searchWebSnippetRunes   = 200
	// 오류 메시지와 제품 이름으로 검색하는 일이 많아 영어 결과를 앞에 둔다. 다른 언어 결과는 빠지지 않는다.
	searchDefaultLanguage = "en"
)

var searchMeshProviders = []string{"tavily", "exa", "both"}

var searchLanguagePattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]{2,4})?$`)

type searchWebOptions struct {
	query string
	limit int
	json  bool
	// provider는 이번 실행에서 defaults.search.mesh_provider 대신 쓸 search-mesh provider다. 비어 있으면 설정을 따른다.
	provider string
}

type searchWebResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
	// Providers는 --provider both에서 이 결과를 돌려준 provider다.
	Providers []string `json:"providers,omitempty"`
}

type searchWebOutput struct {
	SchemaVersion int    `json:"schema_version"`
	Method        string `json:"method"`
	Provider      string `json:"provider,omitempty"`
	Query         string `json:"query"`
	URL           string `json:"url,omitempty"`
	// Failed는 --provider both에서 실패한 provider다. 하나라도 있으면 종료 코드는 2다.
	Failed  []string          `json:"failed,omitempty"`
	Results []searchWebResult `json:"results"`
}

// searchWebRequested는 -- 앞에 --web이 있는지 본다. index나 model 하위 명령보다 먼저 봐야 웹 질의가 로컬 모델을 건드리지 않는다.
func searchWebRequested(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--":
			return false
		case "-m", "--limit", "-limit", "--provider", "-provider":
			i++
		case "--web", "-web":
			return true
		default:
			// --web=false는 flag 패키지가 거짓으로 읽으므로 로컬 검색이다. 읽을 수 없는 값은 웹 검색 파서가 사용법 오류로 알린다.
			if name, value, ok := strings.Cut(args[i], "="); ok && (name == "--web" || name == "-web") {
				enabled, err := strconv.ParseBool(value)
				return err != nil || enabled
			}
		}
	}
	return false
}

func parseSearchWebOptions(args []string, stderr io.Writer) (searchWebOptions, error) {
	set := newFlagSet("search")
	set.SetOutput(stderr)
	options := searchWebOptions{limit: 10}
	set.Bool("web", false, "search the web")
	set.IntVar(&options.limit, "m", 10, "maximum results")
	set.IntVar(&options.limit, "limit", 10, "maximum results")
	set.BoolVar(&options.json, "json", false, "emit JSON")
	set.StringVar(&options.provider, "provider", "", "search-mesh provider")
	if err := parseReordered(set, args); err != nil {
		return options, err
	}
	if options.provider != "" && !slices.Contains(searchMeshProviders, options.provider) {
		return options, errors.New(T("cli.usage", searchWebUsage))
	}
	if options.limit < 1 || options.limit > 100 || set.NArg() != 1 || strings.TrimSpace(set.Arg(0)) == "" {
		return options, errors.New(T("cli.usage", searchWebUsage))
	}
	options.query = set.Arg(0)
	return options, nil
}

func searchWebClient() *http.Client {
	return &http.Client{Timeout: searchWebTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func runSearchWeb(options searchWebOptions, stdout, stderr io.Writer, getenv func(string) string, client *http.Client) int {
	output := searchWebOutput{SchemaVersion: 1, Query: options.query, Results: []searchWebResult{}}
	meshURL := configuredString(activeConfig.Defaults.Search.MeshURL, "")
	if meshURL == "" && options.provider != "" {
		fmt.Fprintln(stderr, T("grep.failed", T("grep.web.provider_without_mesh")))
		return 2
	}
	if meshURL == "" {
		output.Method, output.URL = "duckduckgo", searchDuckDuckGoURL(options.query)
		if options.json {
			return searchWebEncode(output, 0, stdout, stderr)
		}
		if _, err := fmt.Fprintln(stdout, output.URL); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	}
	// 남이 고칠 수 있는 설정 파일이면 mesh_url을 바꿔 토큰을 다른 곳으로 보내게 할 수 있다. notify webhook과 같은 규칙을 쓴다.
	if activeConfig.commandSafety != nil {
		fmt.Fprintln(stderr, T("grep.failed", T("grep.web.unsafe", activeConfig.commandSafety)))
		return 2
	}
	token, tokenSource := getenv(searchMeshTokenEnv), searchMeshTokenEnv
	if token == "" {
		token, tokenSource = configuredString(activeConfig.Defaults.Search.MeshToken, ""), "defaults.search.mesh_token"
	}
	if token == "" {
		fmt.Fprintln(stderr, T("grep.failed", T("grep.web.token_missing", searchMeshTokenEnv)))
		return 2
	}
	provider := options.provider
	if provider == "" {
		provider = configuredString(activeConfig.Defaults.Search.MeshProvider, "tavily")
	}
	if provider != "exa" && options.limit > searchTavilyMaxResults {
		fmt.Fprintln(stderr, T("grep.failed", T("grep.web.tavily_limit", searchTavilyMaxResults)))
		return 2
	}
	providers := []string{provider}
	if provider == "both" {
		// 두 provider를 비교했을 때 Exa가 공식 문서와 원인 글을 더 자주 앞에 냈다. 병합 순서에서 Exa를 먼저 둔다.
		providers = []string{"exa", "tavily"}
	}
	lists := make([][]searchWebResult, len(providers))
	errs := make([]error, len(providers))
	var wait sync.WaitGroup
	for index, name := range providers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			lists[index], errs[index] = searchMeshQuery(client, meshURL, name, token, tokenSource, options.query, options.limit)
		}()
	}
	wait.Wait()
	code := 0
	var succeeded [][]searchWebResult
	for index, err := range errs {
		if err != nil {
			fmt.Fprintln(stderr, T("grep.failed", err))
			output.Failed = append(output.Failed, providers[index])
			code = 2
			continue
		}
		succeeded = append(succeeded, lists[index])
	}
	if len(succeeded) == 0 {
		return 2
	}
	results := succeeded[0]
	if len(results) > options.limit {
		results = results[:options.limit]
	}
	if provider == "both" {
		results = searchWebMerge(providers, lists, errs, options.limit)
	}
	output.Method, output.Provider, output.Results = "search-mesh", provider, results
	if code == 0 && len(results) == 0 {
		code = 1
	}
	if options.json {
		return searchWebEncode(output, code, stdout, stderr)
	}
	for index, result := range results {
		title := result.Title
		if title == "" {
			title = result.URL
		}
		text := title + "\n  " + result.URL
		if len(result.Providers) > 0 {
			text += "  (" + strings.Join(result.Providers, ", ") + ")"
		}
		text += "\n"
		if result.Snippet != "" {
			text += "  " + searchWebShorten(result.Snippet) + "\n"
		}
		if index > 0 {
			text = "\n" + text
		}
		if _, err := io.WriteString(stdout, text); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	return code
}

// searchWebMerge는 provider 결과를 한 줄씩 번갈아 고르고, 같은 문서를 가리키는 URL은 처음 것 하나에 provider를 모은다.
func searchWebMerge(providers []string, lists [][]searchWebResult, errs []error, limit int) []searchWebResult {
	merged := []searchWebResult{}
	seen := map[string]int{}
	// 개수가 limit에 닿은 뒤에도 끝까지 돌아, 이미 고른 결과와 같은 뒤 순위 URL의 provider를 모은다.
	for rank := 0; ; rank++ {
		more := false
		for index, list := range lists {
			if errs[index] != nil || rank >= len(list) {
				continue
			}
			more = true
			result := list[rank]
			key := searchWebURLKey(result.URL)
			if at, ok := seen[key]; ok {
				merged[at].Providers = append(merged[at].Providers, providers[index])
				continue
			}
			if len(merged) == limit {
				continue
			}
			result.Providers = []string{providers[index]}
			seen[key] = len(merged)
			merged = append(merged, result)
		}
		if !more {
			break
		}
	}
	return merged
}

// searchWebURLKey는 같은 문서를 가리키는 URL을 같게 본다. Tavily와 Exa는 www와 끝의 /를 서로 다르게 돌려준다.
func searchWebURLKey(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return raw
	}
	host := strings.TrimPrefix(strings.ToLower(parsed.Host), "www.")
	return host + strings.TrimSuffix(parsed.EscapedPath(), "/") + "?" + parsed.RawQuery
}

// validateSearchMeshURL은 quality 서버 URL 규칙에 더해 query와 fragment를 막는다. 그 뒤에 /<provider>/search를 붙이기 때문이다.
func validateSearchMeshURL(raw string) error {
	if err := validateQualityServer(raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return errors.New("search-mesh URL must not have a query or fragment")
	}
	return nil
}

func searchDuckDuckGoURL(query string) string {
	return "https://duckduckgo.com/?q=" + url.QueryEscape(query)
}

func searchWebEncode(output searchWebOutput, code int, stdout, stderr io.Writer) int {
	if err := json.NewEncoder(stdout).Encode(output); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return code
}

func searchWebShorten(text string) string {
	runes := []rune(text)
	if len(runes) <= searchWebSnippetRunes {
		return text
	}
	return string(runes[:searchWebSnippetRunes]) + "…"
}

// searchMeshQuery는 게이트웨이의 /<provider>/search로 그 provider의 요청 본문을 보낸다. search-mesh는 본문과 응답을 바꾸지 않는다.
func searchMeshQuery(client *http.Client, meshURL, provider, token, tokenSource, query string, limit int) ([]searchWebResult, error) {
	var payload map[string]any
	if provider == "exa" {
		payload = map[string]any{"query": query, "numResults": limit, "contents": map[string]any{"highlights": map[string]any{"maxCharacters": searchExaHighlightChars}}}
	} else {
		// content는 페이지 조각을 기본 3개까지 이어 붙여 길고 markdown 표가 섞인다. 조각 하나면 요약 한 줄로 충분하다.
		payload = map[string]any{"query": query, "max_results": limit, "chunks_per_source": 1}
		if language := configuredString(activeConfig.Defaults.Search.Language, searchDefaultLanguage); language != "" {
			payload["language"] = language
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.JoinPath(meshURL, provider, "search")
	if err != nil {
		return nil, errors.New(T("grep.web.failed", err))
	}
	request, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New(T("grep.web.failed", err))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, errors.New(T("grep.web.failed", err))
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, searchWebMaxBody+1))
	if err != nil {
		return nil, errors.New(T("grep.web.failed", err))
	}
	if len(data) > searchWebMaxBody {
		return nil, errors.New(T("grep.web.too_large", searchWebMaxBody>>20))
	}
	if response.StatusCode != http.StatusOK {
		return nil, searchMeshStatusError(response.StatusCode, provider, tokenSource, data)
	}
	return searchMeshParse(data)
}

func searchMeshStatusError(status int, provider, tokenSource string, data []byte) error {
	var body struct {
		Error struct {
			Code       string `json:"code"`
			Message    string `json:"message"`
			RetryAfter string `json:"retry_after"`
		} `json:"error"`
		Detail struct {
			Error string `json:"error"`
		} `json:"detail"`
	}
	// 오류 본문의 모양은 게이트웨이, Tavily, Exa마다 다르다. 읽지 못한 칸은 비워 두고 아래에서 본문 앞부분을 보인다.
	_ = json.Unmarshal(data, &body)
	switch {
	case status == http.StatusUnauthorized && body.Error.Code == "unauthorized":
		return errors.New(T("grep.web.unauthorized", tokenSource))
	case status == http.StatusServiceUnavailable && body.Error.Code == "all_accounts_exhausted":
		return errors.New(T("grep.web.exhausted", provider, sanitizeSearchText(body.Error.RetryAfter)))
	}
	detail := body.Error.Message
	if detail == "" {
		detail = body.Detail.Error
	}
	if detail == "" {
		detail = strings.Join(strings.Fields(string(data)), " ")
	}
	return errors.New(T("grep.web.status", status, sanitizeSearchText(searchWebShorten(detail))))
}

func searchMeshParse(data []byte) ([]searchWebResult, error) {
	var body struct {
		Results []struct {
			Title      string   `json:"title"`
			URL        string   `json:"url"`
			Content    string   `json:"content"`
			Highlights []string `json:"highlights"`
			Text       string   `json:"text"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, errors.New(T("grep.web.bad_response", err))
	}
	if body.Results == nil {
		return nil, errors.New(T("grep.web.bad_response", "no results field"))
	}
	results := make([]searchWebResult, 0, len(body.Results))
	for _, item := range body.Results {
		snippet := item.Content
		if snippet == "" {
			snippet = strings.Join(item.Highlights, " … ")
		}
		if snippet == "" {
			snippet = item.Text
		}
		results = append(results, searchWebResult{
			Title:   sanitizeSearchText(strings.TrimSpace(item.Title)),
			URL:     sanitizeSearchText(item.URL),
			Snippet: sanitizeSearchText(strings.Join(strings.Fields(snippet), " ")),
		})
	}
	return results, nil
}

func runSearchWebArgs(args []string, stdout, stderr io.Writer) int {
	options, err := parseSearchWebOptions(args, stderr)
	if err != nil {
		if !errors.Is(err, errFlagReported) && !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, err)
		}
		return 2
	}
	return runSearchWeb(options, stdout, stderr, os.Getenv, searchWebClient())
}
