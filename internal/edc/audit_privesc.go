package edc

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 권한 상승 점검은 로컬 계정이 root를 얻는 데 쓰는 길을 막는 장치가 켜져 있는지 본다.

type auditLSM struct {
	Err     error
	Modules []string
	// Values는 읽은 원천과 그 값이다. 근거에 읽은 순서대로 보인다.
	Values      [][2]string
	AppArmor    string
	AppArmorErr error
	SELinux     string
	SELinuxErr  error
	// Enforced는 enforce 모드인 AppArmor 프로필의 수다. ProfilesErr가 nil일 때만 뜻이 있다. 프로필 목록은 root만 읽는다.
	Enforced    int
	ProfilesErr error
}

const (
	auditLSMPath      = "/sys/kernel/security/lsm"
	auditAppArmorPath = "/sys/module/apparmor/parameters/enabled"
	auditSELinuxPath  = "/sys/fs/selinux/enforce"
	auditLockdownPath = "/sys/kernel/security/lockdown"
	// 모듈이 켜져 있어도 프로필이 모두 complain 모드이거나 하나도 없으면 강제 적용되는 정책이 없다.
	auditAppArmorProfilesPath = "/sys/kernel/security/apparmor/profiles"
)

func collectAuditLSM(sources auditSources, facts *auditFacts) {
	lsm := &facts.LSM
	text, err := readTrimmed(sources.file(auditLSMPath))
	if err != nil {
		lsm.Err = err
		return
	}
	lsm.Modules = strings.Split(text, ",")
	lsm.Values = append(lsm.Values, [2]string{auditLSMPath, text})
	lsm.AppArmor, lsm.AppArmorErr = readTrimmed(sources.file(auditAppArmorPath))
	if lsm.AppArmorErr == nil {
		lsm.Values = append(lsm.Values, [2]string{auditAppArmorPath, lsm.AppArmor})
	}
	if slices.Contains(lsm.Modules, "apparmor") {
		var profiles string
		profiles, lsm.ProfilesErr = readTrimmed(sources.file(auditAppArmorProfilesPath))
		if lsm.ProfilesErr == nil {
			total := 0
			for _, line := range strings.Split(profiles, "\n") {
				if strings.TrimSpace(line) == "" {
					continue
				}
				total++
				if strings.HasSuffix(strings.TrimSpace(line), "(enforce)") {
					lsm.Enforced++
				}
			}
			lsm.Values = append(lsm.Values, [2]string{auditAppArmorProfilesPath, fmt.Sprintf("%d enforce / %d", lsm.Enforced, total)})
		}
	}
	lsm.SELinux, lsm.SELinuxErr = readTrimmed(sources.file(auditSELinuxPath))
	if lsm.SELinuxErr == nil {
		lsm.Values = append(lsm.Values, [2]string{auditSELinuxPath, lsm.SELinux})
	}
	// lockdown은 근거로만 보인다. 기본 Ubuntu도 [none]이라 판정에 넣으면 기본 설정의 호스트가 모두 warn이 된다.
	if lockdown, err := readTrimmed(sources.file(auditLockdownPath)); err == nil {
		lsm.Values = append(lsm.Values, [2]string{auditLockdownPath, lockdown})
	}
}

func auditKernelLSM(facts auditFacts) Result {
	const id = "kernel.lsm"
	lsm := facts.LSM
	if lsm.Err != nil {
		return auditSkip(id, auditLSMPath, lsm.Err)
	}
	apparmor := slices.Contains(lsm.Modules, "apparmor")
	selinux := slices.Contains(lsm.Modules, "selinux")
	var bad, enforcing []string
	next := ""
	// unknown은 AppArmor가 켜져 있지만 enforce 모드의 프로필이 있는지 읽지 못한 이유다. 그때는 강제 적용 여부를 판정할 수 없다.
	var unknown error
	switch {
	case !apparmor && !selinux:
		bad = append(bad, T("audit.kernel.lsm_none"))
		next = "cat " + auditLSMPath
	case apparmor && lsm.AppArmorErr != nil:
		bad = append(bad, T("audit.kernel.lsm_apparmor_unread", infoSingleLine(lsm.AppArmorErr.Error())))
		next = "aa-status"
	case apparmor && lsm.AppArmor != "Y":
		bad = append(bad, T("audit.kernel.lsm_apparmor_off", lsm.AppArmor))
		next = "aa-status"
	case apparmor && lsm.ProfilesErr != nil:
		unknown = lsm.ProfilesErr
	case apparmor && lsm.Enforced == 0:
		bad = append(bad, T("audit.kernel.lsm_apparmor_no_enforce"))
		next = "aa-status"
	case apparmor:
		enforcing = append(enforcing, "apparmor")
	}
	switch {
	case selinux && lsm.SELinuxErr != nil:
		bad = append(bad, T("audit.kernel.lsm_selinux_unread", infoSingleLine(lsm.SELinuxErr.Error())))
		next = cmp.Or(next, "getenforce")
	case selinux && lsm.SELinux == "0":
		bad = append(bad, T("audit.kernel.lsm_selinux_off"))
		next = cmp.Or(next, "getenforce")
	case selinux:
		enforcing = append(enforcing, "selinux")
	}
	var result Result
	// 한 모듈이라도 강제 적용 중이면 접근 통제가 있는 것이다. 다른 모듈이 꺼져 있어도 warn이 아니다.
	switch {
	case len(enforcing) > 0:
		result = auditResult(id, StatusPass, T("audit.kernel.lsm_ok", strings.Join(enforcing, ", ")))
	// 프로필 목록은 root만 읽는다. 읽지 못했는데 pass로 적으면 보지 않은 정책을 강제 적용 중이라고 하는 셈이다.
	case unknown != nil:
		result = auditSkip(id, auditAppArmorProfilesPath, unknown)
	default:
		result = auditResult(id, StatusWarn, T("audit.kernel.lsm_bad", strings.Join(bad, ", ")))
		result.Next = next
	}
	values := make([]string, 0, len(lsm.Values))
	for _, value := range lsm.Values {
		values = append(values, value[0]+" = "+value[1])
	}
	result.Evidence = []Evidence{{Label: T("audit.evidence.values"), Value: strings.Join(values, "\n")}}
	return result
}

// auditSUIDDirLimit는 한 디렉터리에서 읽는 항목의 상한이다. 항목이 수만 개인 PATH 디렉터리가 audit 전체를 늦추지 않게 한다.
const auditSUIDDirLimit = 20000

// auditSUIDExtraDirs는 root PATH에 없어도 보는 디렉터리다. 관리자가 직접 넣은 binary가 주로 여기 있다.
var auditSUIDExtraDirs = []string{"/usr/local/bin", "/usr/local/sbin"}

type auditSUIDFile struct {
	Path string
	// Link는 PATH 디렉터리에서 이 파일을 가리키는 symlink다. 파일이 PATH 디렉터리에 직접 있으면 비어 있다.
	Link       string
	Mode       fs.FileMode
	UID        uint32
	UIDKnown   bool
	Capability bool
	Package    string
	ModTime    time.Time
	ChangeTime time.Time
}

type auditSUID struct {
	Err  error
	NoDB bool
	// Files는 setuid·setgid bit나 file capability가 있는 일반 파일이다.
	Files []auditSUIDFile
	// Checked는 capability까지 읽은 일반 파일의 수다.
	Checked int
	// Unread는 읽지 못한 디렉터리나 capability이고, UnreadErr는 그 첫 오류다.
	Unread    []string
	UnreadErr error
	// Limited는 항목이 상한을 넘어 끝까지 읽지 않은 디렉터리다.
	Limited []string

	// seen은 이미 본 파일이다. 여러 symlink가 한 파일을 가리켜도 한 번만 알린다.
	seen map[string]bool
}

func (suid *auditSUID) unread(path string, err error) {
	suid.Unread = append(suid.Unread, path)
	if suid.UnreadErr == nil {
		suid.UnreadErr = err
	}
}

// collectAuditSUID는 root PATH 디렉터리의 바로 아래 항목만 본다. 하위 디렉터리까지 내려가면 /usr/lib 같은 큰 트리를 읽게 된다.
func collectAuditSUID(sources auditSources, facts *auditFacts, limit int) {
	suid := &facts.SUID
	dpkg := true
	if _, err := os.Stat(sources.file("/var/lib/dpkg/info")); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			suid.Err = err
			return
		}
		// dpkg 기록이 없는 호스트는 rpm 기록이 있고 rpm으로 물을 수 있을 때만 판정한다.
		if !auditHasRPMDB(sources) || sources.rpmOwner == nil {
			suid.NoDB = true
			return
		}
		dpkg = false
	}
	// /bin이 /usr/bin을 가리키는 usrmerge 호스트에서 같은 파일을 두 번 알리지 않게 실제 경로로 비교한다.
	seen := map[string]bool{}
	for _, dir := range append(slices.Clone(facts.PathDirs), auditSUIDExtraDirs...) {
		resolved, err := filepath.EvalSymlinks(sources.file(dir))
		if err != nil {
			// 없는 디렉터리는 볼 것이 없다. 그 밖의 오류는 보지 못한 것이라 알린다.
			if !errors.Is(err, fs.ErrNotExist) {
				suid.unread(dir, err)
			}
			continue
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		collectAuditSUIDDir(sources, suid, dir, limit)
	}
	if len(suid.Files) == 0 {
		return
	}
	paths := make([]string, 0, len(suid.Files))
	for _, file := range suid.Files {
		paths = append(paths, file.Path)
	}
	if !dpkg {
		for index := range suid.Files {
			owner, err := sources.rpmOwner(suid.Files[index].Path)
			if err != nil {
				// 소속을 묻지 못한 파일을 패키지 밖의 파일로 알리면 오탐이다. 판정하지 않는다.
				suid.Files, suid.Err = nil, err
				return
			}
			suid.Files[index].Package = owner
		}
		return
	}
	owners, found := auditDpkgOwners(sources, paths)
	if !found {
		suid.NoDB = true
		return
	}
	for index := range suid.Files {
		suid.Files[index].Package = owners[suid.Files[index].Path]
	}
}

// auditRPMDBDirs는 rpm 기록이 있는 디렉터리다. 새 배포판은 sysimage 아래에 둔다.
var auditRPMDBDirs = []string{"/var/lib/rpm", "/usr/lib/sysimage/rpm"}

func auditHasRPMDB(sources auditSources) bool {
	return slices.ContainsFunc(auditRPMDBDirs, func(dir string) bool {
		info, err := os.Stat(sources.file(dir))
		return err == nil && info.IsDir()
	})
}

// auditRPMTimeout은 rpm -qf 한 번의 상한이다. rpm 기록이 잠겨 있을 때 audit 전체가 멈추지 않게 한다.
const auditRPMTimeout = 5 * time.Second

// auditRPMNotOwned는 rpm -qf가 어느 패키지에도 없는 파일에 적는 문구다. LC_ALL=C로 실행해 이 문구를 고정한다.
const auditRPMNotOwned = "is not owned by any package"

// parseRPMOwner는 "rpm -qf --queryformat '%{NAME}\n' <path>"의 출력을 읽는다. 패키지가 없는 파일은 이름이 비고 오류도 없다.
func parseRPMOwner(output string, runErr error) (string, error) {
	if strings.Contains(output, auditRPMNotOwned) {
		return "", nil
	}
	if runErr != nil {
		return "", fmt.Errorf("rpm -qf: %s", infoSingleLine(cmp.Or(strings.TrimSpace(output), runErr.Error())))
	}
	name, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	if name == "" {
		return "", errors.New("rpm -qf: no output")
	}
	return name, nil
}

func collectAuditSUIDDir(sources auditSources, suid *auditSUID, dir string, limit int) {
	handle, err := os.Open(sources.file(dir))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			suid.unread(dir, err)
		}
		return
	}
	defer handle.Close()
	entries, err := handle.ReadDir(limit + 1)
	collectAuditSUIDEntries(sources, suid, dir, entries, err, limit)
}

// collectAuditSUIDEntries는 디렉터리에서 읽은 항목을 본다. readErr는 그 읽기가 돌려준 오류다.
func collectAuditSUIDEntries(sources auditSources, suid *auditSUID, dir string, entries []fs.DirEntry, readErr error, limit int) {
	err := readErr
	// 일부만 읽고 오류가 나도 읽은 항목은 본다. 나머지를 보지 못했다는 것은 알린다.
	if err != nil && !errors.Is(err, io.EOF) {
		suid.unread(dir, err)
	}
	if len(entries) > limit {
		entries = entries[:limit]
		suid.Limited = append(suid.Limited, dir)
	}
	for _, entry := range entries {
		path, link := filepath.Join(dir, entry.Name()), ""
		var info fs.FileInfo
		var err error
		switch {
		case entry.Type().IsRegular():
			info, err = entry.Info()
		// symlink를 실행하면 대상 파일의 setuid bit와 capability가 적용된다. 대상이 PATH 밖에 있어도 본다.
		case entry.Type()&fs.ModeSymlink != 0:
			var target string
			if target, _, err = auditRootExecResolve(sources, path); err == nil {
				path, link = target, path
				info, err = os.Stat(sources.file(target))
			}
		default:
			continue
		}
		if err != nil || !info.Mode().IsRegular() || suid.seen[path] {
			continue
		}
		if suid.seen == nil {
			suid.seen = map[string]bool{}
		}
		suid.seen[path] = true
		special := info.Mode()&(fs.ModeSetuid|fs.ModeSetgid) != 0
		capability := false
		if sources.fileCapability != nil {
			capability, err = sources.fileCapability(sources.file(path))
			switch {
			// 파일에 그 xattr이 없거나 파일 시스템이 xattr을 지원하지 않으면 capability가 없는 것이다.
			case errors.Is(err, syscall.ENODATA) || errors.Is(err, syscall.ENOTSUP):
				capability = false
				suid.Checked++
			case err != nil:
				capability = false
				suid.unread(path, err)
			default:
				suid.Checked++
			}
		} else {
			suid.Checked++
		}
		if !special && !capability {
			continue
		}
		file := auditSUIDFile{Path: path, Link: link, Mode: info.Mode(), Capability: capability, ModTime: info.ModTime()}
		if sources.owner != nil {
			file.UID, file.UIDKnown = sources.owner(info)
		}
		if sources.ctime != nil {
			file.ChangeTime, _ = sources.ctime(info)
		}
		suid.Files = append(suid.Files, file)
	}
}

func auditFileSUID(facts auditFacts) Result {
	const id = "file.suid"
	suid := facts.SUID
	if suid.NoDB {
		return auditResult(id, StatusSkip, T("audit.file.suid_no_db"))
	}
	if suid.Err != nil {
		return auditSkip(id, "dpkg/rpm", suid.Err)
	}
	var unowned []auditSUIDFile
	for _, file := range suid.Files {
		if file.Package == "" {
			unowned = append(unowned, file)
		}
	}
	// 하나도 읽지 못했으면 capability가 붙은 파일이 없다고 판정할 근거가 없다.
	if suid.Checked == 0 && len(unowned) == 0 && suid.UnreadErr != nil {
		return auditSkip(id, suid.Unread[0], suid.UnreadErr)
	}
	var result Result
	if len(unowned) == 0 {
		result = auditResult(id, StatusPass, T("audit.file.suid_ok", len(suid.Files)))
	} else {
		result = auditResult(id, StatusWarn, T("audit.file.suid_bad", len(unowned)))
		items := make([]string, 0, len(unowned))
		for _, file := range unowned {
			details := []string{file.Mode.String()}
			if file.UIDKnown {
				details = append(details, fmt.Sprintf("uid %d", file.UID))
			}
			if file.Capability {
				details = append(details, T("audit.file.suid_capability"))
			}
			details = append(details, T("audit.ssh.key_changed_at", auditLoginTime(auditLater(file.ChangeTime, file.ModTime))))
			head := file.Path
			if file.Link != "" {
				head = file.Link + " -> " + file.Path
			}
			items = append(items, auditItem(head, details, []string{T("audit.file.suid_no_package")}))
		}
		result.Evidence = []Evidence{{Label: T("audit.evidence.files"), Value: strings.Join(items, "\n")}}
		result.Next = "ls -l " + quoteLocalShellWord(unowned[0].Path)
	}
	for _, dir := range suid.Limited {
		result.Warnings = append(result.Warnings, T("audit.file.suid_limit", dir, auditSUIDDirLimit))
	}
	if len(suid.Unread) > 0 {
		result.Warnings = append(result.Warnings, T("audit.file.suid_unread", len(suid.Unread), strings.Join(suid.Unread[:min(len(suid.Unread), 3)], ", ")))
	}
	return result
}

// auditSudoEscapeCommands는 shell을 띄우거나 임의 명령을 실행하거나 root 소유 파일을 덮어쓸 수 있는 프로그램이다. 비밀번호 없이 허용하면 root shell과 같다.
var auditSudoEscapeCommands = []string{
	"apt", "apt-get", "awk", "bash", "chmod", "chown", "cp", "dash", "dd", "docker", "dpkg", "ed", "emacs", "env",
	"find", "fish", "gawk", "gdb", "git", "journalctl", "ksh", "less", "lua", "man", "more", "mount", "mv", "nano",
	"nmap", "node", "nvim", "perl", "php", "pip", "pip3", "python", "python3", "rsync", "ruby", "scp", "sed", "sh",
	"ssh", "strace", "su", "sudo", "systemctl", "tar", "tcpdump", "tee", "vi", "vim", "xargs", "zsh",
}

// auditSudoEscapes는 인자가 없거나 wildcard가 있는 목록의 명령이다. 인자를 고정했거나 ""로 금지한 명령은 판정하지 않는다.
func auditSudoEscapes(commands []auditSudoCommand) []auditSudoCommand {
	var escapes []auditSudoCommand
	for _, command := range commands {
		// root가 아닌 계정으로만 실행하는 규칙은 root shell을 주지 않는다. 그 계정의 권한만 준다.
		if !sudoRunasRoot(command.Runas) {
			continue
		}
		// sudoers는 인자에서 *, ?, [...]를 wildcard로 읽는다. 하나라도 있으면 인자가 고정되지 않는다.
		if command.Args != "" && !strings.ContainsAny(command.Args, "*?[") {
			continue
		}
		name := filepath.Base(command.Command)
		// python3.12, perl5.36처럼 버전이 붙은 이름도 같은 프로그램이다.
		if slices.Contains(auditSudoEscapeCommands, name) || slices.Contains(auditSudoEscapeCommands, strings.TrimRight(name, "0123456789.")) {
			escapes = append(escapes, command)
		}
	}
	return escapes
}

// sudoRunasRoot는 Runas 칸이 root로 실행하게 하는지다. 칸이 없으면 sudo의 기본값인 root다.
// Runas_Alias는 펼치지 않으므로 별칭 이름은 root를 담을 수 있다고 본다.
func sudoRunasRoot(runas string) bool {
	users, _, _ := strings.Cut(runas, ":")
	if strings.TrimSpace(users) == "" {
		// "(:group)"처럼 group만 적으면 사용자는 sudo를 부른 계정 그대로다.
		return !strings.Contains(runas, ":")
	}
	// 목록은 앞에서부터 읽고 나중에 맞는 항목이 이긴다. "(ALL, !root)"는 root를 뺀 목록이다.
	// 부정한 별칭은 root를 담았는지 모르므로 root를 빼는 것으로 보지 않는다.
	root := false
	for _, user := range strings.Split(users, ",") {
		user = strings.TrimSpace(user)
		negated := strings.HasPrefix(user, "!")
		user = strings.TrimSpace(strings.TrimPrefix(user, "!"))
		switch {
		case user == "root" || user == "ALL" || user == "#0":
			root = !negated
		case sudoAliasName(user) && !negated:
			root = true
		}
	}
	return root
}

func auditSudoEscape(facts auditFacts) Result {
	const id = "user.sudo_escape"
	if facts.SudoErr != nil {
		return auditSkip(id, "/etc/sudoers", facts.SudoErr)
	}
	escapes := auditSudoEscapes(facts.SudoCommands)
	var result Result
	if len(escapes) == 0 {
		result = auditResult(id, StatusPass, T("audit.account.sudo_escape_ok"))
	} else {
		result = auditResult(id, StatusWarn, T("audit.account.sudo_escape_bad", len(escapes)))
		items := make([]string, 0, len(escapes))
		for _, escape := range escapes {
			command := strings.TrimSpace(escape.Command + " " + escape.Args)
			if escape.Runas != "" {
				command = "(" + escape.Runas + ") " + command
			}
			items = append(items, auditItem(fmt.Sprintf("%s:%d", escape.File, escape.Line), []string{escape.User, command}, nil))
		}
		result.Evidence = []Evidence{{Label: T("audit.evidence.rules"), Value: strings.Join(items, "\n")}}
		result.Next = "sudo grep -n NOPASSWD " + quoteLocalShellWord(escapes[0].File)
	}
	if facts.SudoUnknownAlias > 0 {
		result.Warnings = append(result.Warnings, T("audit.account.sudo_escape_alias", facts.SudoUnknownAlias))
	}
	return result
}

// auditRootExecCronDirs는 run-parts가 root로 돌리는 디렉터리다. 그 안의 스크립트가 그대로 대상이다.
var auditRootExecCronDirs = []string{"/etc/cron.hourly", "/etc/cron.daily", "/etc/cron.weekly", "/etc/cron.monthly"}

// auditRootExecKeys는 systemd가 unit의 User로 실행하는 명령 설정이다.
var auditRootExecKeys = []string{"ExecStart", "ExecStartPre", "ExecStartPost", "ExecStop", "ExecStopPost", "ExecReload"}

const auditRootExecUnitDir = "/etc/systemd/system"

// auditRootExecLinkLimit는 symlink를 따라가는 횟수의 상한이다. 서로를 가리키는 symlink에서 끝나게 한다. Linux의 상한과 같다.
const auditRootExecLinkLimit = 40

type auditRootExecTarget struct {
	// Job은 대상을 처음 실행한 작업이다. "파일:줄"이거나 cron.daily 같은 디렉터리의 스크립트 경로다.
	Job  string
	Path string
	Mode fs.FileMode
	// UIDKnown이 false면 소유자를 읽지 못해 소유자 조건을 판정하지 않는다.
	UID      uint32
	UIDKnown bool
	// Dirs는 작업이 적은 경로에서 대상 파일까지 가며 지나는 모든 디렉터리다. symlink가 놓인 디렉터리도 들어간다.
	// 그 가운데 하나에라도 쓸 수 있으면 그 아래 항목을 지우고 새로 만들어 root가 실행할 파일을 바꿀 수 있다.
	Dirs []auditRootExecDir
}

type auditRootExecDir struct {
	Path     string
	Mode     fs.FileMode
	UID      uint32
	UIDKnown bool
}

type auditRootExec struct {
	// Found는 cron 파일이나 unit 디렉터리를 하나라도 읽었다는 표시다. 하나도 없으면 판정하지 않는다.
	Found   bool
	Targets []auditRootExecTarget
	// Unjudged는 대상을 정하지 못한 작업이다. 절대 경로가 아니거나 변수가 있거나 대상 파일이 없다.
	Unjudged []string
	// Unread는 권한 때문에 읽지 못한 작업 파일이고, UnreadErr는 그 첫 오류다.
	Unread    []string
	UnreadErr error
}

func (rootExec *auditRootExec) unread(path string, err error) {
	rootExec.Unread = append(rootExec.Unread, path)
	if rootExec.UnreadErr == nil {
		rootExec.UnreadErr = err
	}
}

// auditRootExecCommandPath는 명령의 첫 낱말이다. 따옴표로 감싼 경로는 따옴표를 벗긴다.
// shell wrapper와 변수는 실제로 무엇을 실행할지 해석해야 알 수 있어 판정하지 않는다.
func auditRootExecCommandPath(command string) (string, bool) {
	command = strings.TrimSpace(command)
	var word string
	if command != "" && (command[0] == '"' || command[0] == '\'') {
		end := strings.IndexByte(command[1:], command[0])
		if end < 0 {
			return "", false
		}
		word = command[1 : end+1]
	} else {
		word, _, _ = strings.Cut(command, " ")
		word, _, _ = strings.Cut(word, "\t")
	}
	if !filepath.IsAbs(word) || strings.ContainsAny(word, "$%") {
		return "", false
	}
	return filepath.Clean(word), true
}

// auditRootExecResolve는 호스트 경로의 symlink를 sources.root 안에서 푼다. filepath.EvalSymlinks는 절대 경로 symlink를 root 밖으로 따라간다.
// dirs는 지나온 디렉터리를 지나온 순서로 한 번씩 담는다.
func auditRootExecResolve(sources auditSources, path string) (string, []string, error) {
	resolved := "/"
	var dirs []string
	rest := strings.Split(strings.TrimPrefix(filepath.Clean(path), "/"), "/")
	links := 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		if !slices.Contains(dirs, resolved) {
			dirs = append(dirs, resolved)
		}
		next := filepath.Join(resolved, name)
		info, err := os.Lstat(sources.file(next))
		if err != nil {
			return "", nil, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		links++
		if links > auditRootExecLinkLimit {
			return "", nil, &fs.PathError{Op: "readlink", Path: path, Err: syscall.ELOOP}
		}
		target, err := os.Readlink(sources.file(next))
		if err != nil {
			return "", nil, err
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return resolved, dirs, nil
}

func (rootExec *auditRootExec) add(sources auditSources, seen map[string]bool, job, command string) {
	path, ok := auditRootExecCommandPath(command)
	if !ok {
		rootExec.Unjudged = append(rootExec.Unjudged, job)
		return
	}
	rootExec.addPath(sources, seen, job, path)
	if script, ok := auditRootExecScript(command); ok {
		rootExec.addPath(sources, seen, job, script)
	}
	for _, file := range auditRootExecInitFiles(command) {
		rootExec.addPath(sources, seen, job, file)
	}
}

func (rootExec *auditRootExec) addPath(sources auditSources, seen map[string]bool, job, path string) {
	resolved, dirs, err := auditRootExecResolve(sources, path)
	var info fs.FileInfo
	if err == nil {
		info, err = os.Stat(sources.file(resolved))
	}
	// root가 아니면 /root 아래 같은 대상을 읽지 못한다. 없는 파일로 세지 않고 읽지 못한 경로로 알린다.
	if errors.Is(err, fs.ErrPermission) {
		rootExec.unread(path, err)
		return
	}
	if err != nil || info.IsDir() {
		rootExec.Unjudged = append(rootExec.Unjudged, job)
		return
	}
	if seen[resolved] {
		return
	}
	seen[resolved] = true
	target := auditRootExecTarget{Job: job, Path: resolved, Mode: info.Mode()}
	if sources.owner != nil {
		target.UID, target.UIDKnown = sources.owner(info)
	}
	for _, path := range dirs {
		stat, err := os.Stat(sources.file(path))
		if err != nil {
			continue
		}
		dir := auditRootExecDir{Path: path, Mode: stat.Mode()}
		if sources.owner != nil {
			dir.UID, dir.UIDKnown = sources.owner(stat)
		}
		target.Dirs = append(target.Dirs, dir)
	}
	rootExec.Targets = append(rootExec.Targets, target)
}

func (rootExec *auditRootExec) read(sources auditSources, path string) (string, bool) {
	data, err := os.ReadFile(sources.file(path))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			rootExec.unread(path, err)
		}
		return "", false
	}
	rootExec.Found = true
	return string(data), true
}

// auditRootExecFragment는 unit 하나를 이루는 파일이다. 본문 뒤에 drop-in이 이름 순서로 온다.
type auditRootExecFragment struct {
	Path string
	Text string
}

// auditRootExecCommand는 unit의 명령 하나다. Job은 "파일:줄"이다.
type auditRootExecCommand struct {
	Job     string
	Command string
	key     string
	// privileged는 접두 문자 '+'나 '!'가 붙은 명령이다. systemd는 User=와 상관없이 root로 실행한다.
	privileged bool
}

// auditRootExecUnit은 unit의 [Service] 명령 가운데 root로 실행하는 것이다. drop-in이 User=와 명령을 바꿀 수 있어 모든 파일을 끝까지 읽고 정한다.
// User=가 root가 아닌 unit에서는 접두 문자로 root 권한을 받은 명령만 남는다.
func auditRootExecUnit(fragments []auditRootExecFragment) []auditRootExecCommand {
	user := ""
	var commands []auditRootExecCommand
	for _, fragment := range fragments {
		section := ""
		for number, line := range strings.Split(fragment.Text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] == '#' || line[0] == ';' {
				continue
			}
			if strings.HasPrefix(line, "[") {
				section = line
				continue
			}
			if section != "[Service]" {
				continue
			}
			key, value, found := strings.Cut(line, "=")
			if !found {
				continue
			}
			key, value = strings.TrimSpace(key), strings.TrimSpace(value)
			switch {
			case key == "User":
				user = value
			// 빈 ExecStart=는 그 설정에 앞서 적은 명령을 모두 지운다. systemd는 그 뒤의 명령만 실행한다.
			case slices.Contains(auditRootExecKeys, key) && value == "":
				commands = slices.DeleteFunc(commands, func(command auditRootExecCommand) bool { return command.key == key })
			case slices.Contains(auditRootExecKeys, key):
				command := strings.TrimLeft(value, "-@+!:")
				prefix := value[:len(value)-len(command)]
				commands = append(commands, auditRootExecCommand{
					Job: fragment.Path + ":" + strconv.Itoa(number+1), Command: command, key: key,
					// "!!"는 ambient capability가 있는 커널에서 User=의 계정으로 실행한다. '!' 하나와 '+'만 root다.
					privileged: strings.Contains(prefix, "+") || strings.Count(prefix, "!") == 1,
				})
			}
		}
	}
	if user == "" || user == "root" || user == "0" {
		return commands
	}
	return slices.DeleteFunc(commands, func(command auditRootExecCommand) bool { return !command.privileged })
}

// auditRootExecPackageUnitDirs는 패키지가 unit을 두는 디렉터리다. /etc에 drop-in만 있는 unit의 본문을 여기서 읽는다.
var auditRootExecPackageUnitDirs = []string{"/usr/lib/systemd/system", "/lib/systemd/system"}

// auditRootExecInterpreters는 첫 인자로 받은 스크립트를 실행하는 프로그램이다. 그 스크립트를 바꾸면 root가 실행할 내용이 바뀐다.
var auditRootExecInterpreters = []string{"bash", "dash", "ksh", "lua", "node", "nodejs", "perl", "php", "python", "ruby", "sh", "zsh"}

// auditRootExecValueOptions는 인터프리터가 값을 다음 낱말로 받는 option이다. 같은 글자가 다른 인터프리터에서는 값이 없는 flag라
// (python -O, bash -C) 인터프리터마다 따로 둔다.
var auditRootExecValueOptions = map[string][]string{
	"python": {"-W", "-X"},
	"perl":   {"-I"},
	"ruby":   {"-C", "-E", "-I", "-r"},
	"node":   {"-r", "--import", "--require"},
	"nodejs": {"-r", "--import", "--require"},
	"lua":    {"-l"},
	"php":    {"-d"},
	"bash":   {"-O", "-o", "--init-file", "--rcfile"},
	"dash":   {"-o"},
	"ksh":    {"-o"},
	"sh":     {"-o"},
	"zsh":    {"-o"},
}

// auditRootExecInitFiles는 bash가 --rcfile, --init-file로 받은 초기화 파일이다. -i로 실행한 bash는 스크립트보다 이 파일을 먼저 실행한다.
// bash는 대화형일 때만 이 파일을 읽으므로 -i가 없으면 돌려주지 않는다. 첫 스크립트 뒤의 낱말은 스크립트의 인자라 보지 않는다.
func auditRootExecInitFiles(command string) []string {
	words := auditRootExecWords(command)
	if len(words) < 3 || strings.TrimRight(filepath.Base(words[0]), "0123456789.") != "bash" {
		return nil
	}
	var files []string
	interactive := false
	for index := 1; index < len(words); index++ {
		word := words[index]
		switch {
		// -i는 "-il"처럼 다른 짧은 옵션과 묶일 수 있다.
		case len(word) > 1 && word[0] == '-' && word[1] != '-' && strings.Contains(word, "i") && !slices.Contains(auditRootExecValueOptions["bash"], word):
			interactive = true
		case (word == "--rcfile" || word == "--init-file") && index+1 < len(words):
			index++
			if value := words[index]; filepath.IsAbs(value) && !strings.ContainsAny(value, "$%") {
				files = append(files, filepath.Clean(value))
			}
		case slices.Contains(auditRootExecValueOptions["bash"], word):
			index++
		case !strings.HasPrefix(word, "-"):
			index = len(words)
		}
	}
	if !interactive {
		return nil
	}
	return files
}

// auditRootExecWords는 명령을 낱말로 나눈다. 따옴표 안의 공백은 나누지 않고 따옴표는 벗긴다.
func auditRootExecWords(command string) []string {
	var words []string
	var word strings.Builder
	quote, inWord := rune(0), false
	for _, char := range command {
		switch {
		case quote != 0:
			if char == quote {
				quote = 0
			} else {
				word.WriteRune(char)
			}
		case char == '"' || char == '\'':
			quote, inWord = char, true
		case char == ' ' || char == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(char)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

// auditRootExecScript는 인터프리터가 실행하는 스크립트의 절대 경로다. -c, -e, -m은 파일이 아니라 코드나 모듈 이름을 받으므로 거기서 멈춘다.
func auditRootExecScript(command string) (string, bool) {
	words := auditRootExecWords(command)
	if len(words) < 2 {
		return "", false
	}
	// python3.12, perl5.36처럼 버전이 붙은 이름도 같은 프로그램이다.
	interpreter := strings.TrimRight(filepath.Base(words[0]), "0123456789.")
	if !slices.Contains(auditRootExecInterpreters, interpreter) {
		return "", false
	}
	skipValue := false
	for _, word := range words[1:] {
		if skipValue {
			skipValue = false
			continue
		}
		if word == "-c" || word == "-e" || word == "-m" {
			return "", false
		}
		// "-W ignore"처럼 값을 다음 낱말로 받는 option은 그 값을 스크립트로 읽지 않는다.
		if slices.Contains(auditRootExecValueOptions[interpreter], word) {
			skipValue = true
			continue
		}
		if strings.HasPrefix(word, "-") {
			continue
		}
		if !filepath.IsAbs(word) || strings.ContainsAny(word, "$%") {
			return "", false
		}
		return filepath.Clean(word), true
	}
	return "", false
}

// auditRunPartsRuns는 run-parts가 이 이름의 파일을 실행하는지다. Debian은 영문자, 숫자, '_', '-'만 있는 이름을 실행한다.
// 그 밖의 배포판은 편집기 백업과 패키지가 남긴 파일의 접미사만 건너뛴다.
func auditRunPartsRuns(name string, debian bool) bool {
	if debian {
		return name != "" && strings.IndexFunc(name, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
		}) < 0
	}
	for _, suffix := range []string{"~", ",", ".rpmsave", ".rpmorig", ".rpmnew", ".swp", ",v"} {
		if strings.HasSuffix(name, suffix) {
			return false
		}
	}
	return !strings.HasPrefix(name, ".")
}

// collectAuditRootExec는 root로 도는 cron 작업과 systemd service가 실행하는 파일을 찾는다.
// unit은 /etc/systemd/system 바로 아래만 읽는다. drop-in과 /usr/lib/systemd/system은 보지 않는다.
func collectAuditRootExec(sources auditSources, facts *auditFacts) {
	rootExec := &facts.RootExec
	seen := map[string]bool{}
	_, err := os.Stat(sources.file("/etc/debian_version"))
	debian := err == nil
	cronFiles := []string{"/etc/crontab"}
	if matches, err := filepath.Glob(sources.file("/etc/cron.d/*")); err == nil {
		for _, match := range matches {
			if name := filepath.Base(match); !strings.HasPrefix(name, ".") {
				cronFiles = append(cronFiles, filepath.Join("/etc/cron.d", name))
			}
		}
	}
	for _, path := range cronFiles {
		text, ok := rootExec.read(sources, path)
		if !ok {
			continue
		}
		for _, job := range parseCrontab(path, text, "", true) {
			if job.User == "root" {
				rootExec.add(sources, seen, job.Name, job.Command)
			}
		}
	}
	// Debian은 crontabs 아래에, RHEL은 cron 아래에 root의 crontab을 둔다. 사용자 칸이 없다.
	for _, path := range []string{"/var/spool/cron/crontabs/root", "/var/spool/cron/root"} {
		if text, ok := rootExec.read(sources, path); ok {
			for _, job := range parseCrontab(path, text, "root", false) {
				rootExec.add(sources, seen, job.Name, job.Command)
			}
		}
	}
	for _, dir := range auditRootExecCronDirs {
		entries, err := os.ReadDir(sources.file(dir))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				rootExec.unread(dir, err)
			}
			continue
		}
		rootExec.Found = true
		for _, entry := range entries {
			if entry.IsDir() || !auditRunPartsRuns(entry.Name(), debian) {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			// run-parts는 실행 권한이 있는 파일만 실행한다. 권한이 없는 메모나 설정 파일은 root 작업이 아니다.
			if resolved, _, err := auditRootExecResolve(sources, path); err == nil {
				if info, err := os.Stat(sources.file(resolved)); err == nil && info.Mode().Perm()&0o111 == 0 {
					continue
				}
			}
			rootExec.add(sources, seen, path, path)
		}
	}
	entries, err := os.ReadDir(sources.file(auditRootExecUnitDir))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			rootExec.unread(auditRootExecUnitDir, err)
		}
		return
	}
	rootExec.Found = true
	// unit 이름마다 본문 경로를 정한다. /etc에 drop-in 디렉터리만 있으면 본문은 패키지 디렉터리에 있다.
	mains := map[string]string{}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case strings.HasSuffix(name, ".service") && !entry.IsDir():
			mains[name] = filepath.Join(auditRootExecUnitDir, name)
		case strings.HasSuffix(name, ".service.d") && entry.IsDir():
			name = strings.TrimSuffix(name, ".d")
		default:
			continue
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		main, found := mains[name]
		for _, dir := range auditRootExecPackageUnitDirs {
			if found {
				break
			}
			if _, err := os.Stat(sources.file(filepath.Join(dir, name))); err == nil {
				main, found = filepath.Join(dir, name), true
			}
		}
		if !found {
			continue
		}
		// mask한 unit은 /dev/null을 가리킨다. 대상이 일반 파일인 symlink만 읽는다.
		resolved, _, err := auditRootExecResolve(sources, main)
		if err != nil {
			continue
		}
		if info, err := os.Stat(sources.file(resolved)); err != nil || !info.Mode().IsRegular() {
			continue
		}
		text, ok := rootExec.read(sources, resolved)
		if !ok {
			continue
		}
		fragments := []auditRootExecFragment{{Path: main, Text: text}}
		dropins, _ := filepath.Glob(sources.file(filepath.Join(auditRootExecUnitDir, name+".d", "*.conf")))
		slices.Sort(dropins)
		for _, dropin := range dropins {
			path := filepath.Join(auditRootExecUnitDir, name+".d", filepath.Base(dropin))
			if text, ok := rootExec.read(sources, path); ok {
				fragments = append(fragments, auditRootExecFragment{Path: path, Text: text})
			}
		}
		for _, command := range auditRootExecUnit(fragments) {
			rootExec.add(sources, seen, command.Job, command.Command)
		}
	}
}

// auditRootExecProblems는 대상을 root가 아닌 사용자가 바꿀 수 있는 이유다. 누구나 쓸 수 있거나 root가 아닌 소유자면 fail, group만 쓸 수 있으면 warn이다.
// group의 gid는 읽지 않으므로, group이 root여도 group-writable이면 warn이다.
func auditRootExecProblems(target auditRootExecTarget) (fails, warns []string) {
	if target.Mode.Perm()&0o002 != 0 {
		fails = append(fails, T("audit.file.root_exec_file_world"))
	}
	if target.UIDKnown && target.UID != 0 {
		fails = append(fails, T("audit.file.root_exec_file_owner", target.UID))
	}
	if target.Mode.Perm()&0o020 != 0 {
		warns = append(warns, T("audit.file.root_exec_file_group"))
	}
	for _, dir := range target.Dirs {
		if dir.Mode.Perm()&0o002 != 0 {
			fails = append(fails, T("audit.file.root_exec_dir_world", dir.Path))
		}
		if dir.UIDKnown && dir.UID != 0 {
			fails = append(fails, T("audit.file.root_exec_dir_owner", dir.Path, dir.UID))
		}
		if dir.Mode.Perm()&0o020 != 0 {
			warns = append(warns, T("audit.file.root_exec_dir_group", dir.Path))
		}
	}
	return fails, warns
}

func auditRootExecMode(mode fs.FileMode, uid uint32, known bool) string {
	if known {
		return fmt.Sprintf("%s  uid %d", mode, uid)
	}
	return mode.String()
}

func auditFileRootExec(facts auditFacts) Result {
	const id = "file.root_exec"
	rootExec := facts.RootExec
	if !rootExec.Found {
		if rootExec.UnreadErr != nil {
			return auditSkip(id, rootExec.Unread[0], rootExec.UnreadErr)
		}
		return auditResult(id, StatusSkip, T("audit.file.root_exec_none"))
	}
	var items []string
	failed, warned := 0, 0
	next := ""
	for _, target := range rootExec.Targets {
		fails, warns := auditRootExecProblems(target)
		if len(fails) == 0 && len(warns) == 0 {
			continue
		}
		if len(fails) > 0 {
			failed++
		} else {
			warned++
		}
		if next == "" {
			next = "ls -ld " + quoteLocalShellWord(target.Path)
		}
		details := []string{target.Job, auditRootExecMode(target.Mode, target.UID, target.UIDKnown)}
		for _, dir := range target.Dirs {
			if dir.Mode.Perm()&0o022 != 0 || (dir.UIDKnown && dir.UID != 0) {
				details = append(details, dir.Path+"  "+auditRootExecMode(dir.Mode, dir.UID, dir.UIDKnown))
			}
		}
		items = append(items, auditItem(target.Path, details, append(fails, warns...)))
	}
	var result Result
	switch {
	case failed > 0:
		result = auditResult(id, StatusFail, T("audit.file.root_exec_bad", failed, len(rootExec.Targets)))
		result.Error = &DiagnosticError{Kind: "permission", Message: result.Summary}
	case warned > 0:
		result = auditResult(id, StatusWarn, T("audit.file.root_exec_group", warned, len(rootExec.Targets)))
	case len(rootExec.Targets) == 0 && len(rootExec.Unread) > 0:
		// 읽지 못한 것만 있으면 확인한 대상이 없다. pass로 적으면 보지 않은 것을 안전하다고 하는 셈이다.
		result = auditSkip(id, rootExec.Unread[0], rootExec.UnreadErr)
	default:
		result = auditResult(id, StatusPass, T("audit.file.root_exec_ok", len(rootExec.Targets)))
	}
	if len(items) > 0 {
		result.Next = next
		result.Evidence = []Evidence{{Label: T("audit.evidence.files"), Value: strings.Join(items, "\n")}}
	}
	if len(rootExec.Unjudged) > 0 {
		result.Warnings = append(result.Warnings, T("audit.file.root_exec_unjudged", len(rootExec.Unjudged), strings.Join(rootExec.Unjudged[:min(len(rootExec.Unjudged), 3)], ", ")))
	}
	if len(rootExec.Unread) > 0 {
		result.Warnings = append(result.Warnings, T("audit.file.root_exec_unread", len(rootExec.Unread), strings.Join(rootExec.Unread[:min(len(rootExec.Unread), 3)], ", ")))
	}
	return result
}
