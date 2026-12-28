package edc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	remoteConfigLimit = 1 << 20
	remoteHostLimit   = 1000
	remoteGroupLimit  = 100
	remoteStepLimit   = 100
	remoteTagLimit    = 20
	remoteMaxTimeout  = 24 * time.Hour
)

// remoteReservedGroups는 edc remote의 positional 자리를 나중에 하위 command로 쓸 여지를 남긴다.
var remoteReservedGroups = map[string]struct{}{
	"run": {}, "list": {}, "plan": {}, "hosts": {}, "groups": {},
}

func remoteReservedGroup(name string) bool {
	_, reserved := remoteReservedGroups[name]
	return reserved
}

type remoteHost struct {
	Name   string   `yaml:"name"`
	Target string   `yaml:"target"`
	Tags   []string `yaml:"tags"`
}

type remoteInventory struct {
	Hosts    []remoteHost               `yaml:"hosts"`
	Groups   map[string][]string        `yaml:"groups"`
	Parallel int                        `yaml:"parallel"`
	Options  map[string]remoteGroupOpts `yaml:"group_options"`
}

type remoteGroupOpts struct {
	Parallel int `yaml:"parallel"`
	// Local은 edc top --group이 이 그룹에 --local 행을 더한다는 뜻이다. 다른 명령은 읽지 않는다.
	Local bool `yaml:"local"`
}

type remoteStep struct {
	Name    string
	Command string
	Upload  *remoteUpload
	Verify  string
	Timeout time.Duration
	Tags    []string
	// WarnOnFailure면 실패를 WARN으로 남기고 다음 step을 실행한다.
	WarnOnFailure bool
}

type remoteUpload struct {
	Source      string
	Destination string
	Mode        string
}

type remoteRecipe struct {
	Name  string
	Steps []remoteStep
}

type remoteRecipeFile struct {
	Name  string           `yaml:"name"`
	Steps []remoteStepFile `yaml:"steps"`
}

type remoteStepFile struct {
	Name    string            `yaml:"name"`
	Command string            `yaml:"command"`
	Upload  *remoteUploadFile `yaml:"upload"`
	Verify  string            `yaml:"verify"`
	Timeout string            `yaml:"timeout"`
	Tags    []string          `yaml:"tags"`
	// OnFailure는 "fail"이나 "warn"이다. 비어 있으면 "fail"이다.
	OnFailure string `yaml:"on_failure"`
}

type remoteUploadFile struct {
	Source      string `yaml:"source"`
	Destination string `yaml:"destination"`
	Mode        string `yaml:"mode"`
}

const (
	remoteOnFailureFail = "fail"
	remoteOnFailureWarn = "warn"
)

func loadRemoteInventory(path string) (remoteInventory, error) {
	var inventory remoteInventory
	if err := decodeRemoteYAML(path, &inventory); err != nil {
		return inventory, fmt.Errorf("inventory %q: %w", path, err)
	}
	return inventory, validateRemoteInventory(&inventory)
}

// validateRemoteHost trims and checks one host. index is zero-based and only names the host in an empty-name message.
func validateRemoteHost(host *remoteHost, index int) error {
	host.Name = strings.TrimSpace(host.Name)
	host.Target = strings.TrimSpace(host.Target)
	if host.Name == "" {
		return errors.New(T("remote.error.host_name_empty", index+1))
	}
	if host.Target == "" {
		host.Target = host.Name
	}
	if strings.HasPrefix(host.Target, "-") {
		return errors.New(T("remote.error.host_target_dash", host.Name))
	}
	tags, err := normalizeRemoteTags(host.Tags, fmt.Sprintf("host %q", host.Name))
	if err != nil {
		return err
	}
	host.Tags = tags
	return nil
}

func validateRemoteInventory(inventory *remoteInventory) error {
	if len(inventory.Hosts) == 0 {
		return errors.New(T("remote.error.inventory_no_host"))
	}
	if len(inventory.Hosts) > remoteHostLimit {
		return errors.New(T("remote.error.inventory_host_limit", remoteHostLimit))
	}
	if len(inventory.Groups) == 0 {
		return errors.New(T("remote.error.inventory_no_group"))
	}
	if len(inventory.Groups) > remoteGroupLimit {
		return errors.New(T("remote.error.inventory_group_limit", remoteGroupLimit))
	}
	if inventory.Parallel < 0 || inventory.Parallel > remoteHostLimit {
		return errors.New(T("remote.error.inventory_parallel_range", remoteHostLimit))
	}
	hosts := make(map[string]struct{}, len(inventory.Hosts))
	for index := range inventory.Hosts {
		host := &inventory.Hosts[index]
		if err := validateRemoteHost(host, index); err != nil {
			return err
		}
		if _, exists := hosts[host.Name]; exists {
			return errors.New(T("remote.error.duplicate_host", host.Name))
		}
		hosts[host.Name] = struct{}{}
	}
	for group, members := range inventory.Groups {
		if strings.TrimSpace(group) == "" || len(members) == 0 {
			return errors.New(T("remote.error.group_empty"))
		}
		if remoteReservedGroup(group) {
			return errors.New(T("remote.error.group_reserved", group))
		}
		seen := make(map[string]struct{}, len(members))
		for _, member := range members {
			if _, exists := hosts[member]; !exists {
				return errors.New(T("remote.error.group_unknown_host", group, member))
			}
			if _, exists := seen[member]; exists {
				return errors.New(T("remote.error.group_duplicate_host", group, member))
			}
			seen[member] = struct{}{}
		}
	}
	for group, options := range inventory.Options {
		if _, exists := inventory.Groups[group]; !exists {
			return errors.New(T("remote.error.options_unknown_group", group))
		}
		// local만 둔 그룹은 parallel이 없다(0). 그 밖에는 parallel이 1 이상이어야 한다.
		if (options.Parallel != 0 || !options.Local) && (options.Parallel < 1 || options.Parallel > remoteHostLimit) {
			return errors.New(T("remote.error.group_parallel_range", group, remoteHostLimit))
		}
	}
	return nil
}

func remoteGroupNames(inventory remoteInventory) []string {
	groups := make([]string, 0, len(inventory.Groups))
	for group := range inventory.Groups {
		groups = append(groups, group)
	}
	sort.Strings(groups)
	return groups
}

func remoteParallelForGroup(inventory remoteInventory, group string, override int) int {
	if override > 0 {
		return override
	}
	if options, exists := inventory.Options[group]; exists && options.Parallel > 0 {
		return options.Parallel
	}
	if inventory.Parallel > 0 {
		return inventory.Parallel
	}
	return 1
}

func loadRemoteRecipe(path string, defaultTimeout time.Duration) (remoteRecipe, error) {
	if defaultTimeout <= 0 || defaultTimeout > remoteMaxTimeout {
		return remoteRecipe{}, errors.New(T("remote.error.default_timeout_range", remoteMaxTimeout))
	}
	var file remoteRecipeFile
	if err := decodeRemoteYAML(path, &file); err != nil {
		return remoteRecipe{}, fmt.Errorf("recipe %q: %w", path, err)
	}
	return buildRemoteRecipe(file, defaultTimeout)
}

// buildRemoteRecipe checks a decoded recipe and turns it into the form that edc remote runs.
func buildRemoteRecipe(file remoteRecipeFile, defaultTimeout time.Duration) (remoteRecipe, error) {
	if strings.TrimSpace(file.Name) == "" {
		return remoteRecipe{}, errors.New(T("remote.error.recipe_name_empty"))
	}
	if len(file.Steps) == 0 || len(file.Steps) > remoteStepLimit {
		return remoteRecipe{}, errors.New(T("remote.error.recipe_step_range", remoteStepLimit))
	}
	recipe := remoteRecipe{Name: strings.TrimSpace(file.Name), Steps: make([]remoteStep, 0, len(file.Steps))}
	seen := make(map[string]struct{}, len(file.Steps))
	for index, value := range file.Steps {
		step := remoteStep{Name: strings.TrimSpace(value.Name), Command: strings.TrimSpace(value.Command), Verify: strings.TrimSpace(value.Verify), Timeout: defaultTimeout}
		if step.Name == "" {
			return remoteRecipe{}, errors.New(T("remote.error.step_name_command_empty", index+1))
		}
		if step.Command != "" && value.Upload != nil {
			return remoteRecipe{}, errors.New(T("remote.error.step_action_once", index+1))
		}
		if value.Upload != nil {
			source := strings.TrimSpace(value.Upload.Source)
			destination := strings.TrimSpace(value.Upload.Destination)
			if source == "" || destination == "" {
				return remoteRecipe{}, errors.New(T("remote.error.upload_path_empty", index+1))
			}
			if strings.HasPrefix(source, "-") {
				return remoteRecipe{}, errors.New(T("remote.error.upload_source_dash", index+1))
			}
			mode, err := normalizeRemoteUploadMode(strings.TrimSpace(value.Upload.Mode))
			if err != nil {
				return remoteRecipe{}, errors.New(T("remote.error.upload_mode_invalid", index+1, value.Upload.Mode))
			}
			step.Upload = &remoteUpload{Source: source, Destination: destination, Mode: mode}
			step.Command = fmt.Sprintf("upload %s → %s", source, destination)
			if mode != "" {
				step.Command += "  mode " + mode
			}
		}
		if step.Command == "" {
			return remoteRecipe{}, errors.New(T("remote.error.step_name_command_empty", index+1))
		}
		if _, exists := seen[step.Name]; exists {
			return remoteRecipe{}, errors.New(T("remote.error.duplicate_step", step.Name))
		}
		seen[step.Name] = struct{}{}
		tags, err := normalizeRemoteTags(value.Tags, fmt.Sprintf("step %q", step.Name))
		if err != nil {
			return remoteRecipe{}, err
		}
		step.Tags = tags
		switch strings.TrimSpace(value.OnFailure) {
		case "", remoteOnFailureFail:
		case remoteOnFailureWarn:
			step.WarnOnFailure = true
		default:
			return remoteRecipe{}, errors.New(T("remote.error.step_on_failure_invalid", step.Name, value.OnFailure))
		}
		if value.Timeout != "" {
			duration, err := time.ParseDuration(value.Timeout)
			if err != nil || duration <= 0 || duration > remoteMaxTimeout {
				return remoteRecipe{}, errors.New(T("remote.error.step_timeout_invalid", step.Name, value.Timeout))
			}
			step.Timeout = duration
		}
		recipe.Steps = append(recipe.Steps, step)
	}
	return recipe, nil
}

func normalizeRemoteUploadMode(mode string) (string, error) {
	if mode == "" {
		return "", nil
	}
	if (len(mode) != 3 && len(mode) != 4) || (len(mode) == 4 && mode[0] != '0') {
		return "", errors.New("invalid mode")
	}
	if _, err := strconv.ParseUint(mode, 8, 12); err != nil {
		return "", err
	}
	return mode, nil
}

func normalizeRemoteTags(tags []string, owner string) ([]string, error) {
	if len(tags) > remoteTagLimit {
		return nil, errors.New(T("remote.error.tag_limit", owner, remoteTagLimit))
	}
	normalized := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			return nil, errors.New(T("remote.error.tag_empty", owner))
		}
		if _, exists := seen[tag]; exists {
			return nil, errors.New(T("remote.error.duplicate_tag", owner, tag))
		}
		seen[tag] = struct{}{}
		normalized = append(normalized, tag)
	}
	return normalized, nil
}

// stepRunsOnHost는 tag가 없는 step을 모든 host에서 실행하고, tag가 있으면 같은 tag를 가진 host에서만 실행한다.
func stepRunsOnHost(step remoteStep, host remoteHost) bool {
	if len(step.Tags) == 0 {
		return true
	}
	for _, tag := range step.Tags {
		for _, hostTag := range host.Tags {
			if tag == hostTag {
				return true
			}
		}
	}
	return false
}

func stepHostNames(step remoteStep, hosts []remoteHost) []string {
	names := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if stepRunsOnHost(step, host) {
			names = append(names, host.Name)
		}
	}
	return names
}

func decodeRemoteYAML(path string, target interface{}) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(&io.LimitedReader{R: file, N: remoteConfigLimit + 1})
	if err != nil {
		return err
	}
	if len(data) > remoteConfigLimit {
		return errors.New(T("remote.error.file_too_large", remoteConfigLimit))
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New(T("remote.error.single_document"))
		}
		return err
	}
	return nil
}

func hostsForRemoteGroup(inventory remoteInventory, group string) ([]remoteHost, error) {
	members, exists := inventory.Groups[group]
	if !exists {
		return nil, errors.New(T("remote.error.unknown_group", group))
	}
	selected := make(map[string]struct{}, len(members))
	for _, member := range members {
		selected[member] = struct{}{}
	}
	hosts := make([]remoteHost, 0, len(members))
	for _, host := range inventory.Hosts {
		if _, exists := selected[host.Name]; exists {
			hosts = append(hosts, host)
		}
	}
	return hosts, nil
}
