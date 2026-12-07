package edc

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
)

//go:embed locale
var localeFiles embed.FS

const (
	// defaultLanguage는 설정이 없을 때 쓰는 언어다.
	defaultLanguage = "en"
	// languageEnv는 config 파일보다 우선한다. 한 번만 다른 언어로 보고 싶을 때 쓴다.
	languageEnv = "EDC_LANG"
)

// supportedLanguages는 locale 디렉터리에 파일이 있는 언어다.
var supportedLanguages = []string{"en", "ja", "ko"}

// catalog는 언어 하나의 메시지 나무다. 키는 점으로 계층을 나눈다.
type catalog struct {
	language string
	tree     map[string]interface{}
	mu       *sync.RWMutex
	files    map[string]*sync.Once
}

var (
	catalogOnce sync.Once
	catalogs    map[string]catalog
	activeLang  = defaultLanguage
)

func loadCatalogs() {
	catalogOnce.Do(func() {
		catalogs = make(map[string]catalog, len(supportedLanguages))
		for _, language := range supportedLanguages {
			paths, err := fs.Glob(localeFiles, "locale/"+language+"/*.yaml")
			if err != nil {
				continue
			}
			files := make(map[string]*sync.Once, len(paths))
			for _, path := range paths {
				files[strings.TrimSuffix(filepath.Base(path), ".yaml")] = new(sync.Once)
			}
			catalogs[language] = catalog{language: language, tree: map[string]interface{}{}, mu: new(sync.RWMutex), files: files}
		}
	})
}

func (c catalog) loadFile(name string) {
	if name == "history" {
		c.loadFile("help")
	}
	once := c.files[name]
	if once == nil {
		return
	}
	once.Do(func() {
		data, err := localeFiles.ReadFile("locale/" + c.language + "/" + name + ".yaml")
		if err != nil {
			return
		}
		var part map[string]interface{}
		if err := yaml.Unmarshal(data, &part); err != nil {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		mergeTree(c.tree, part)
	})
}

// mergeTree는 나무 둘을 깊이 합친다. 같은 키가 겹치면 나중에 읽은 파일이 이긴다.
func mergeTree(into, from map[string]interface{}) {
	for key, value := range from {
		branch, isBranch := value.(map[string]interface{})
		if !isBranch {
			into[key] = value
			continue
		}
		existing, ok := into[key].(map[string]interface{})
		if !ok {
			existing = map[string]interface{}{}
			into[key] = existing
		}
		mergeTree(existing, branch)
	}
}

// initLanguage는 환경변수와 config 파일을 보고 쓸 언어를 정한다.
// 우선순위는 EDC_LANG, config의 lang, 그리고 기본값 en이다.
func initLanguage() {
	loadCatalogs()
	activeLang = resolveLanguage(os.Getenv(languageEnv), readConfigLanguage())
}

// resolveLanguage는 두 후보에서 쓸 언어를 고른다.
// 환경을 읽지 않는 순수 함수라 test가 사용자의 실제 설정에 기대지 않는다.
func resolveLanguage(fromEnv, fromConfig string) string {
	if language, ok := normalizeLanguage(fromEnv); ok {
		return language
	}
	if language, ok := normalizeLanguage(fromConfig); ok {
		return language
	}
	return defaultLanguage
}

// normalizeLanguage는 ko_KR.UTF-8 같은 값에서 앞의 언어 코드만 본다.
func normalizeLanguage(value string) (string, bool) {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return "", false
	}
	for _, separator := range []string{".", "_", "-"} {
		if index := strings.Index(value, separator); index > 0 {
			value = value[:index]
		}
	}
	for _, language := range supportedLanguages {
		if value == language {
			return language, true
		}
	}
	return "", false
}

func currentLanguage() string {
	loadCatalogs()
	return activeLang
}

// setLanguage는 test가 언어를 바꿔 볼 때 쓴다.
func setLanguage(language string) {
	loadCatalogs()
	if _, ok := catalogs[language]; ok {
		activeLang = language
	}
}

func (c catalog) lookup(key string) (interface{}, bool) {
	section, _, _ := strings.Cut(key, ".")
	switch section {
	case "command":
		c.loadFile("help")
		c.loadFile("history")
	case "help", "option":
		c.loadFile("help")
	case "file":
		// edc file의 검사기는 자기 문구를 file_<이름>.yaml에 둔다. 검사기마다 따로 고치는 파일이라 file.yaml 하나에 모으지 않는다.
		c.loadFile("file")
		for name := range c.files {
			if strings.HasPrefix(name, "file_") {
				c.loadFile(name)
			}
		}
	default:
		c.loadFile(section)
	}
	if c.mu != nil {
		c.mu.RLock()
		defer c.mu.RUnlock()
	}
	var current interface{} = c.tree
	for _, part := range strings.Split(key, ".") {
		branch, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		current, ok = branch[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func (c catalog) text(key string) (string, bool) {
	value, ok := c.lookup(key)
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func (c catalog) list(key string) ([]string, bool) {
	value, ok := c.lookup(key)
	if !ok {
		return nil, false
	}
	items, ok := value.([]interface{})
	if !ok {
		return nil, false
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		result = append(result, text)
	}
	return result, true
}

// T는 키의 메시지를 현재 언어로 돌려준다.
// 번역이 없으면 영어로 내려가고, 영어에도 없으면 키를 그대로 보여 준다.
// 키가 화면에 보이면 번역이 빠졌다는 뜻이므로 조용히 넘어가지 않는다.
func T(key string, args ...interface{}) string {
	loadCatalogs()
	text, ok := catalogs[activeLang].text(key)
	if !ok {
		text, ok = catalogs[defaultLanguage].text(key)
	}
	if !ok {
		return key
	}
	if len(args) == 0 {
		return text
	}
	return fmt.Sprintf(text, args...)
}

// messageError는 package 변수로 두는 error다.
// errors.New(T(...))로 만들면 언어를 정하기 전에 문구가 굳으므로, Error()를 부를 때 번역한다.
// 값이 아니라 pointer를 비교하므로 errors.Is는 그대로 동작한다.
type messageError struct{ key string }

func (err *messageError) Error() string { return T(err.key) }

// TList는 여러 줄짜리 메시지를 돌려준다. usage와 notes가 이 형태다.
func TList(key string) []string {
	loadCatalogs()
	items, ok := catalogs[activeLang].list(key)
	if !ok {
		items, ok = catalogs[defaultLanguage].list(key)
	}
	if !ok {
		return nil
	}
	return items
}

// hasMessage는 키가 어느 언어에든 있는지 본다. test가 빠진 번역을 찾을 때 쓴다.
func hasMessage(language, key string) bool {
	loadCatalogs()
	if _, ok := catalogs[language].text(key); ok {
		return true
	}
	_, ok := catalogs[language].list(key)
	return ok
}

// catalogKeys는 언어 하나가 가진 모든 키를 평탄하게 편다.
func catalogKeys(language string) []string {
	loadCatalogs()
	c := catalogs[language]
	var files []string
	for name := range c.files {
		files = append(files, name)
	}
	sort.Strings(files)
	for _, name := range files {
		c.loadFile(name)
	}
	if c.mu != nil {
		c.mu.RLock()
		defer c.mu.RUnlock()
	}
	var keys []string
	var walk func(prefix string, node interface{})
	walk = func(prefix string, node interface{}) {
		branch, ok := node.(map[string]interface{})
		if !ok {
			keys = append(keys, prefix)
			return
		}
		for name, child := range branch {
			next := name
			if prefix != "" {
				next = prefix + "." + name
			}
			walk(next, child)
		}
	}
	walk("", catalogs[language].tree)
	sort.Strings(keys)
	return keys
}

func configPath() string {
	directory, err := os.UserConfigDir()
	if err != nil && runtime.GOOS != "darwin" {
		return ""
	}
	home, _ := os.UserHomeDir()
	return configPathFor(runtime.GOOS, directory, home, os.Getenv("XDG_CONFIG_HOME"))
}

func configPathFor(platform, userConfigDirectory, home, xdgConfigHome string) string {
	directory := userConfigDirectory
	if platform == "darwin" {
		if filepath.IsAbs(xdgConfigHome) {
			directory = xdgConfigHome
		} else if home != "" {
			directory = filepath.Join(home, ".config")
		} else {
			return ""
		}
	}
	if directory == "" {
		return ""
	}
	return filepath.Join(directory, "edc", "config.toml")
}

// readConfigLanguage는 설정 파일의 lang을 읽는다.
// 파일이 없거나 읽지 못하면 빈 값을 주고, 다음 단계가 기본값을 쓴다.
func readConfigLanguage() string { return readConfigLanguageAt(configPath()) }

// readConfigLanguageAt은 경로를 받아 읽는다.
// os.UserConfigDir은 macOS에서 XDG_CONFIG_HOME을 보지 않으므로,
// test가 환경변수로 격리하려 하면 개발자의 실제 설정을 읽게 된다. 경로를 넘겨 그 문제를 없앤다.
func readConfigLanguageAt(path string) string {
	path = configReadPath(path)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes {
		return ""
	}
	var header struct {
		Lang string `yaml:"lang" toml:"lang"`
	}
	if filepath.Ext(path) == ".toml" {
		if err := toml.Unmarshal(data, &header); err != nil {
			return ""
		}
	} else {
		if err := yaml.Unmarshal(data, &header); err != nil {
			return ""
		}
	}
	return header.Lang
}
