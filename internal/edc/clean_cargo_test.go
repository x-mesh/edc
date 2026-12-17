package edc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// 아래 기대값은 cargo 1.99.1의 cargo metadata가 낸 build_directory로 확인했다.
func TestCleanLocatesCargoBuildDir(t *testing.T) {
	home := cleanTestHome(t)
	other := filepath.Join(t.TempDir(), "x")
	cargoHome := filepath.Join(home, ".cargo")
	spec := func() cleanSpec {
		for _, spec := range cleanCatalog("darwin", home) {
			if spec.id == "cargo-build" {
				return spec
			}
		}
		t.Fatal("darwin has no cargo-build")
		return cleanSpec{}
	}()
	write := func(t *testing.T, dir, name, text string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(filepath.Join(dir, name)) })
	}
	buildDir := func(value string) string { return "[build]\nbuild-dir = \"" + value + "\"\n" }
	locate := func(values map[string]string) (cleanItem, int) {
		var calls atomic.Int32
		deps := cleanTestDeps(home, nil)
		deps.lookupEnv = cleanEnvironment(values)
		deps.measure = func(context.Context, duOptions, duSources) (duScan, error) {
			calls.Add(1)
			return cleanFakeScan(4096), nil
		}
		return cleanScan(context.Background(), deps, []cleanSpec{spec})[0], int(calls.Load())
	}
	configFile := filepath.Join(cargoHome, "config.toml")

	found := []struct {
		name   string
		files  map[string]string
		values map[string]string
		path   string
		by     string
	}{
		{"template after a folder", map[string]string{"config.toml": buildDir(other + "/{workspace-path-hash}")}, nil, other, "config:" + configFile},
		{"no template", map[string]string{"config.toml": buildDir(other)}, nil, other, "config:" + configFile},
		{"dotted key", map[string]string{"config.toml": "build.build-dir = \"" + other + "\"\n"}, nil, other, "config:" + configFile},
		{"cargo-cache-home", map[string]string{"config.toml": buildDir("{cargo-cache-home}/bd/{workspace-path-hash}")}, nil,
			filepath.Join(cargoHome, "bd"), "config:" + configFile},
		// 설정 파일의 상대 경로는 CARGO_HOME의 부모 폴더가 기준이다.
		{"relative path", map[string]string{"config.toml": buildDir("rel/{workspace-path-hash}")}, nil, filepath.Join(home, "rel"), "config:" + configFile},
		// 두 파일이 모두 있으면 Cargo는 확장자 없는 config를 읽고 경고한다.
		{"legacy config wins", map[string]string{"config.toml": buildDir(other + "/a"), "config": buildDir(other + "/b")}, nil,
			other + "/b", "config:" + filepath.Join(cargoHome, "config")},
		{"variable wins over the file", map[string]string{"config.toml": buildDir(other + "/a")},
			map[string]string{"CARGO_BUILD_BUILD_DIR": other + "/c/{workspace-path-hash}"}, other + "/c", "env:CARGO_BUILD_BUILD_DIR"},
	}
	for _, test := range found {
		t.Run(test.name, func(t *testing.T) {
			for name, text := range test.files {
				write(t, cargoHome, name, text)
			}
			item, _ := locate(test.values)
			if item.ReportedPath != test.path || item.LocatedBy != test.by {
				t.Fatalf("reported %q by %q, want %q by %q (status %s %v %q)", item.ReportedPath, item.LocatedBy, test.path, test.by,
					item.Status, item.Reasons, item.Detail)
			}
		})
	}
	t.Run("CARGO_HOME moves the config file", func(t *testing.T) {
		custom := filepath.Join(t.TempDir(), "cargo")
		write(t, custom, "config.toml", buildDir("{cargo-cache-home}/bd/{workspace-path-hash}"))
		item, _ := locate(map[string]string{"CARGO_HOME": custom})
		if item.ReportedPath != filepath.Join(custom, "bd") || item.LocatedBy != "config:"+filepath.Join(custom, "config.toml") {
			t.Fatalf("reported %q by %q", item.ReportedPath, item.LocatedBy)
		}
	})

	unknown := []struct {
		name   string
		file   string
		values map[string]string
		reason string
	}{
		{"per-workspace root", buildDir("{workspace-root}/target/build"), nil, cleanReasonPerWorkspace},
		// /tmp/x{workspace-path-hash}의 고정 부분은 /tmp 전체를 가리키므로 재지 않는다.
		{"template inside a name", buildDir(other + "/x{workspace-path-hash}"), nil, cleanReasonPerWorkspace},
		{"malformed file", "[build\nbuild-dir = 1\n", nil, cleanReasonInvalidConfig},
		{"not a string", "[build]\nbuild-dir = 1\n", nil, cleanReasonInvalidConfig},
		{"relative variable", "", map[string]string{"CARGO_BUILD_BUILD_DIR": "rel"}, cleanReasonInvalidEnv},
		{"empty variable", "", map[string]string{"CARGO_BUILD_BUILD_DIR": ""}, cleanReasonInvalidEnv},
		{"relative CARGO_HOME", buildDir(other), map[string]string{"CARGO_HOME": "rel"}, cleanReasonInvalidEnv},
		{"empty value in the file", buildDir(""), nil, cleanReasonInvalidConfig},
		{"template after another template", buildDir(other + "/{workspace-root}/b"), nil, cleanReasonPerWorkspace},
	}
	for _, test := range unknown {
		t.Run(test.name, func(t *testing.T) {
			if test.file != "" {
				write(t, cargoHome, "config.toml", test.file)
			}
			item, calls := locate(test.values)
			if item.Status != cleanUnknownLocation || len(item.Reasons) != 1 || item.Reasons[0] != test.reason || calls != 0 || item.Detail == "" {
				t.Fatalf("item = %+v, measure calls %d", item, calls)
			}
		})
	}
	// 템플릿 앞 폴더에 Cargo가 만들지 않은 항목이 있으면 그 폴더 전체를 Cargo 캐시로 재지 않는다.
	t.Run("a shared folder before the template is rejected", func(t *testing.T) {
		shared := filepath.Join(home, ".cache")
		write(t, filepath.Join(shared, "06", "22ba6120e3fad1"), "CACHEDIR.TAG", "x")
		write(t, filepath.Join(shared, "zig"), "data", "x")
		write(t, cargoHome, "config.toml", buildDir(shared+"/{workspace-path-hash}"))
		item, calls := locate(nil)
		if item.Status != cleanRejected || len(item.Reasons) != 1 || item.Reasons[0] != cleanReasonSharedFolder || item.Detail != "zig" || calls != 0 {
			t.Fatalf("item = %+v, measure calls %d", item, calls)
		}
		write(t, cargoHome, "config.toml", buildDir("{cargo-cache-home}/{workspace-path-hash}"))
		item, calls = locate(nil)
		if item.Status != cleanRejected || item.Reasons[0] != cleanReasonSharedFolder || item.Detail != "config.toml" || calls != 0 {
			t.Fatalf("item = %+v, measure calls %d", item, calls)
		}
	})
	t.Run("hash folders and .DS_Store are accepted", func(t *testing.T) {
		build := filepath.Join(t.TempDir(), "cb")
		write(t, filepath.Join(build, "0e", "a064d45de2c899"), "CACHEDIR.TAG", "x")
		write(t, build, ".DS_Store", "x")
		write(t, cargoHome, "config.toml", buildDir(build+"/{workspace-path-hash}"))
		item, calls := locate(nil)
		if item.Status != cleanMeasured || item.ReportedPath != build || calls != 1 {
			t.Fatalf("item = %+v, measure calls %d", item, calls)
		}
		// 해시 폴더만 든 폴더는 Cargo 것이라고 확인했으므로 지우는 명령을 보인다.
		if !strings.HasPrefix(item.Cleanup, "rm -rf ") || !strings.HasSuffix(item.Cleanup, "/cb") {
			t.Fatalf("cleanup = %q", item.Cleanup)
		}
	})
	t.Run("a folder without a template shows no command", func(t *testing.T) {
		build := filepath.Join(t.TempDir(), "whole")
		write(t, build, "data", "x")
		write(t, cargoHome, "config.toml", buildDir(build))
		item, _ := locate(nil)
		if item.Status != cleanMeasured || item.Cleanup != "" {
			t.Fatalf("item = %+v", item)
		}
	})
	t.Run("no setting is absent", func(t *testing.T) {
		item, calls := locate(nil)
		if item.Status != cleanAbsent || calls != 0 {
			t.Fatalf("item = %+v, measure calls %d", item, calls)
		}
		write(t, cargoHome, "config.toml", "[profile.dev]\ndebug = 0\n")
		item, calls = locate(nil)
		if item.Status != cleanAbsent || calls != 0 {
			t.Fatalf("item = %+v, measure calls %d", item, calls)
		}
	})
	t.Run("the measured folder leaves the ~/.cache remainder", func(t *testing.T) {
		cache := filepath.Join(home, ".cache")
		build := filepath.Join(cache, "cargo-build")
		write(t, filepath.Join(build, "06", "22ba6120e3fad1"), "CACHEDIR.TAG", "Signature: 8a477f597d28d172789f06886806bc55\n")
		write(t, filepath.Join(cache, "other"), "data", "x")
		write(t, cargoHome, "config.toml", buildDir(build+"/{workspace-path-hash}"))
		var specs []cleanSpec
		for _, spec := range cleanCatalog("darwin", home) {
			if spec.id == "cargo-build" || spec.id == "dot-cache" {
				specs = append(specs, spec)
			}
		}
		items := cleanScan(context.Background(), cleanTestDeps(home, nil), specs)
		if items[0].Status != cleanMeasured || items[0].ResolvedPath != build || items[0].Cleanup != "rm -rf ~/.cache/cargo-build" {
			t.Fatalf("cargo-build = %+v", items[0])
		}
		for _, group := range items[1].Groups {
			if group.Name == "cargo-build" {
				t.Fatalf("dot-cache still counts cargo-build: %+v", items[1].Groups)
			}
		}
		if len(items[1].Excludes) != 1 || items[1].Excludes[0] != "cargo-build" {
			t.Fatalf("dot-cache excludes %v", items[1].Excludes)
		}
	})
}
