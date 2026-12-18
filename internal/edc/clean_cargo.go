package edc

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const (
	cleanReasonInvalidConfig = "invalid_config"
	cleanReasonPerWorkspace  = "per_workspace"
	cleanReasonSharedFolder  = "shared_folder"
	cleanCargoPathHash       = "{workspace-path-hash}"
	cleanCargoBuildDirEnv    = "CARGO_BUILD_BUILD_DIR"
)

// locateCargoBuildDir는 Cargo의 build.build-dir 값에서 모든 작업 공간이 함께 쓰는 고정 폴더를 낸다.
// cargo config get은 nightly에서만 돌아서 $CARGO_HOME의 설정 파일을 직접 읽는다. 프로젝트 폴더의 .cargo/config.toml은
// 실행 위치마다 달라 읽지 않는다.
func (scanner *cleanScanner) locateCargoBuildDir(item *cleanItem) (string, bool) {
	unknown := func(reason, detail string) (string, bool) {
		item.Status, item.Reasons, item.Detail = cleanUnknownLocation, []string{reason}, cleanFirstLine(detail)
		return "", false
	}
	cargoHome := filepath.Join(scanner.home, ".cargo")
	if value, set := scanner.deps.lookupEnv("CARGO_HOME"); set {
		if !filepath.IsAbs(value) {
			item.LocatedBy = "env:CARGO_HOME"
			return unknown(cleanReasonInvalidEnv, "CARGO_HOME="+value)
		}
		cargoHome = value
	}
	if value, set := scanner.deps.lookupEnv(cleanCargoBuildDirEnv); set {
		item.LocatedBy = "env:" + cleanCargoBuildDirEnv
		fixed, hashed, reason := cleanCargoFixedPrefix(value, cargoHome)
		if reason == "" && (value == "" || !filepath.IsAbs(fixed)) {
			reason = cleanReasonInvalidEnv
		}
		if reason != "" {
			return unknown(reason, cleanCargoBuildDirEnv+"="+value)
		}
		return scanner.cargoOwnedFolder(item, filepath.Clean(fixed), hashed)
	}
	file, data, err := scanner.readCargoConfig(cargoHome)
	item.LocatedBy = "env:" + cleanCargoBuildDirEnv
	if errors.Is(err, fs.ErrNotExist) {
		item.Status = cleanAbsent
		return "", false
	}
	item.LocatedBy = "config:" + file
	if err != nil {
		return unknown(cleanReasonInvalidConfig, err.Error())
	}
	var config struct {
		Build struct {
			BuildDir *string `toml:"build-dir"`
		} `toml:"build"`
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		return unknown(cleanReasonInvalidConfig, err.Error())
	}
	if config.Build.BuildDir == nil {
		item.Status = cleanAbsent
		return "", false
	}
	value := *config.Build.BuildDir
	fixed, hashed, reason := cleanCargoFixedPrefix(value, cargoHome)
	if reason == "" && value == "" {
		reason = cleanReasonInvalidConfig
	}
	if reason != "" {
		return unknown(reason, "build.build-dir = "+value)
	}
	// 설정 파일 속 상대 경로는 그 파일이 든 .cargo 폴더의 부모가 기준이다.
	if !filepath.IsAbs(fixed) {
		fixed = filepath.Join(filepath.Dir(cargoHome), fixed)
	}
	return scanner.cargoOwnedFolder(item, filepath.Clean(fixed), hashed)
}

// cleanCargoHashFolder는 {workspace-path-hash}의 첫 경로 조각이다. Cargo는 해시 앞 두 글자로 폴더를 나눈다.
var cleanCargoHashFolder = regexp.MustCompile(`^[0-9a-f]{2}$`)

// cargoOwnedFolder는 해시 템플릿 앞 폴더에 Cargo가 만들지 않은 항목이 있으면 거부한다.
// build-dir = "~/.cache/{workspace-path-hash}"처럼 공용 폴더를 가리키면 그 폴더 전체를 Cargo 캐시로 재게 되기 때문이다.
// 해시 폴더만 들었으면 폴더 전체가 Cargo 것이라 지우는 명령을 보인다. 템플릿이 없는 값은 사용자가 고른 폴더 전체라 보이지 않는다.
func (scanner *cleanScanner) cargoOwnedFolder(item *cleanItem, folder string, hashed bool) (string, bool) {
	if !hashed {
		return folder, true
	}
	entries, err := scanner.deps.readDirPath(folder)
	if err != nil {
		// 읽지 못한 폴더는 측정이 같은 오류를 상태로 남긴다.
		return folder, true
	}
	for _, entry := range entries {
		// Finder가 폴더를 열면 .DS_Store를 남긴다.
		if entry.Name() == ".DS_Store" || entry.IsDir() && cleanCargoHashFolder.MatchString(entry.Name()) {
			continue
		}
		item.ReportedPath = folder
		item.Status, item.Reasons, item.Detail = cleanRejected, []string{cleanReasonSharedFolder}, cleanFirstLine(entry.Name())
		return "", false
	}
	item.owned = true
	return folder, true
}

// readCargoConfig는 Cargo처럼 확장자 없는 config를 config.toml보다 먼저 읽는다. 둘 다 없으면 fs.ErrNotExist를 낸다.
func (scanner *cleanScanner) readCargoConfig(cargoHome string) (string, []byte, error) {
	var last error
	for _, name := range []string{"config", "config.toml"} {
		file := filepath.Join(cargoHome, name)
		var data []byte
		err := scanner.deps.waitPath(file, func() (err error) {
			data, err = os.ReadFile(file)
			return err
		})
		if !errors.Is(err, fs.ErrNotExist) {
			return file, data, err
		}
		last = err
	}
	return "", nil, last
}

// cleanCargoFixedPrefix는 build-dir 템플릿에서 첫 템플릿 앞의 폴더를 내고, 그 템플릿이 {workspace-path-hash}인지 알린다.
// 그 앞에 폴더가 없거나, 템플릿이 이름 중간에서 시작하거나, {workspace-root}면 작업 공간마다 다른 폴더라
// 함께 잴 하나의 폴더가 없다.
func cleanCargoFixedPrefix(value, cargoHome string) (string, bool, string) {
	value = strings.Replace(value, "{cargo-cache-home}", cargoHome, 1)
	index := strings.Index(value, "{")
	if index < 0 {
		return value, false, ""
	}
	prefix := value[:index]
	if prefix == "" || !strings.HasSuffix(prefix, "/") || !strings.HasPrefix(value[index:], cleanCargoPathHash) {
		return "", false, cleanReasonPerWorkspace
	}
	return prefix, true, ""
}
