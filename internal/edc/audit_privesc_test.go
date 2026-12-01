package edc

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func auditKernelLSMFor(t *testing.T, files map[string]string) Result {
	t.Helper()
	root := t.TempDir()
	for path, content := range files {
		writeAuditFile(t, root, path, content, 0o644)
	}
	facts := auditFacts{}
	collectAuditLSM(auditSources{root: root}, &facts)
	return auditKernelLSM(facts)
}

func TestAuditKernelLSMStatus(t *testing.T) {
	const ubuntu = "lockdown,capability,landlock,yama,apparmor,ima,evm\n"
	for _, test := range []struct {
		name  string
		files map[string]string
		want  Status
		next  string
	}{
		{"apparmor enabled", map[string]string{auditLSMPath: ubuntu, auditAppArmorPath: "Y\n", auditAppArmorProfilesPath: "/usr/sbin/cupsd (enforce)\n"}, StatusPass, ""},
		{"no module", map[string]string{auditLSMPath: "lockdown,capability,landlock,yama\n"}, StatusWarn, "cat " + auditLSMPath},
		{"apparmor disabled", map[string]string{auditLSMPath: ubuntu, auditAppArmorPath: "N\n"}, StatusWarn, "aa-status"},
		{"apparmor unreadable", map[string]string{auditLSMPath: ubuntu}, StatusWarn, "aa-status"},
		{"selinux enforcing", map[string]string{auditLSMPath: "capability,yama,selinux\n", auditSELinuxPath: "1\n"}, StatusPass, ""},
		{"selinux unreadable", map[string]string{auditLSMPath: "capability,yama,selinux\n"}, StatusWarn, "getenforce"},
		{"apparmor enforcing beside permissive selinux", map[string]string{auditLSMPath: "capability,apparmor,selinux\n", auditAppArmorPath: "Y\n", auditAppArmorProfilesPath: "/usr/sbin/cupsd (enforce)\n", auditSELinuxPath: "0\n"}, StatusPass, ""},
		{"selinux permissive", map[string]string{auditLSMPath: "capability,yama,selinux\n", auditSELinuxPath: "0\n"}, StatusWarn, "getenforce"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := auditKernelLSMFor(t, test.files)
			if result.Status != test.want || result.Next != test.next || result.Probe != "audit.kernel.lsm" {
				t.Fatalf("result = %+v", result)
			}
			if result.Error != nil {
				t.Fatalf("warn must not carry an error: %+v", result.Error)
			}
			if !strings.Contains(result.Evidence[0].Value, auditLSMPath+" = "+strings.TrimSpace(test.files[auditLSMPath])) {
				t.Fatalf("evidence = %q", result.Evidence[0].Value)
			}
		})
	}
}

func TestAuditKernelLSMSkipsWithoutList(t *testing.T) {
	result := auditKernelLSMFor(t, map[string]string{auditAppArmorPath: "Y\n"})
	if result.Status != StatusSkip || !strings.Contains(result.Summary, auditLSMPath) {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditKernelLSMLockdownIsEvidenceOnly(t *testing.T) {
	for _, lockdown := range []string{"[none] integrity confidentiality", "none integrity [confidentiality]"} {
		files := map[string]string{auditLSMPath: "lockdown,capability,yama,apparmor\n", auditAppArmorPath: "Y\n", auditAppArmorProfilesPath: "/usr/sbin/cupsd (enforce)\n", auditLockdownPath: lockdown + "\n"}
		result := auditKernelLSMFor(t, files)
		if result.Status != StatusPass || !strings.Contains(result.Evidence[0].Value, auditLockdownPath+" = "+lockdown) {
			t.Fatalf("lockdown %q = %+v", lockdown, result)
		}
		files[auditAppArmorPath] = "N\n"
		if result := auditKernelLSMFor(t, files); result.Status != StatusWarn {
			t.Fatalf("lockdown %q with apparmor off = %+v", lockdown, result)
		}
	}
}

// auditFileSUIDRoot는 dpkg 목록에 /usr/bin/passwd만 있는 임시 root다.
func auditFileSUIDRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeAuditFile(t, root, "/var/lib/dpkg/info/passwd.list", "/usr\n/usr/bin\n/usr/bin/passwd\n", 0o644)
	return root
}

func auditFileSUIDFor(t *testing.T, root string, capability func(string) (bool, error), limit int) (auditFacts, Result) {
	t.Helper()
	sources := auditSources{root: root, euid: 1000, fileCapability: capability, owner: func(fs.FileInfo) (uint32, bool) { return 0, true }}
	facts := auditFacts{}
	facts.PathDirs, _, _ = auditPathEntries(sources)
	collectAuditSUID(sources, &facts, limit)
	return facts, auditFileSUID(facts)
}

func TestAuditFileSUIDPassesForPackageFiles(t *testing.T) {
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/usr/bin/passwd", "x", 0o755|os.ModeSetuid)
	writeAuditFile(t, root, "/usr/bin/ls", "x", 0o755)
	_, result := auditFileSUIDFor(t, root, nil, auditSUIDDirLimit)
	if result.Status != StatusPass || result.Summary != T("audit.file.suid_ok", 1) || result.Probe != "audit.file.suid" {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditFileSUIDWarnsOutsidePackages(t *testing.T) {
	for _, test := range []struct {
		name       string
		mode       fs.FileMode
		capability bool
	}{
		{"setuid", 0o755 | os.ModeSetuid, false},
		{"setgid", 0o755 | os.ModeSetgid, false},
		{"capability", 0o755, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := auditFileSUIDRoot(t)
			writeAuditFile(t, root, "/usr/bin/passwd", "x", 0o755|os.ModeSetuid)
			writeAuditFile(t, root, "/usr/local/bin/rootme", "x", test.mode)
			capability := func(path string) (bool, error) {
				return test.capability && filepath.Base(path) == "rootme", nil
			}
			_, result := auditFileSUIDFor(t, root, capability, auditSUIDDirLimit)
			if result.Status != StatusWarn || result.Summary != T("audit.file.suid_bad", 1) || result.Next != "ls -l /usr/local/bin/rootme" {
				t.Fatalf("result = %+v", result)
			}
			if result.Error != nil {
				t.Fatalf("warn must not carry an error: %+v", result.Error)
			}
			info, err := os.Stat(filepath.Join(root, "usr/local/bin/rootme"))
			if err != nil {
				t.Fatal(err)
			}
			value := result.Evidence[0].Value
			if !strings.Contains(value, "/usr/local/bin/rootme") || !strings.Contains(value, info.Mode().String()) || !strings.Contains(value, "uid 0") ||
				strings.Contains(value, "/usr/bin/passwd") || strings.Contains(value, T("audit.file.suid_capability")) != test.capability {
				t.Fatalf("evidence = %q", value)
			}
			if test.mode&(os.ModeSetuid|os.ModeSetgid) != 0 && info.Mode()&(os.ModeSetuid|os.ModeSetgid) == 0 {
				t.Fatalf("the file system dropped the special bit: %v", info.Mode())
			}
		})
	}
}

func TestAuditFileSUIDReadsSymlinkedDirectoryOnce(t *testing.T) {
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/usr/bin/rootme", "x", 0o755|os.ModeSetuid)
	if err := os.Symlink("usr/bin", filepath.Join(root, "bin")); err != nil {
		t.Fatal(err)
	}
	facts, result := auditFileSUIDFor(t, root, nil, auditSUIDDirLimit)
	if len(facts.SUID.Files) != 1 || result.Status != StatusWarn || strings.Count(result.Evidence[0].Value, "rootme") != 1 {
		t.Fatalf("files = %+v, result = %+v", facts.SUID.Files, result)
	}
}

func TestAuditFileSUIDSkipsSubdirectories(t *testing.T) {
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/usr/local/bin/tools/rootme", "x", 0o755|os.ModeSetuid)
	if _, result := auditFileSUIDFor(t, root, nil, auditSUIDDirLimit); result.Status != StatusPass || result.Summary != T("audit.file.suid_ok", 0) {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditFileSUIDStopsAtDirectoryLimit(t *testing.T) {
	root := auditFileSUIDRoot(t)
	for _, name := range []string{"a", "b", "c"} {
		writeAuditFile(t, root, "/usr/local/sbin/"+name, "x", 0o755)
	}
	_, result := auditFileSUIDFor(t, root, nil, 2)
	if result.Status != StatusPass || len(result.Warnings) != 1 || result.Warnings[0] != T("audit.file.suid_limit", "/usr/local/sbin", auditSUIDDirLimit) {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditFileSUIDCapabilityErrors(t *testing.T) {
	for _, test := range []struct {
		name     string
		err      error
		want     Status
		warnings int
	}{
		{"no attribute", syscall.ENODATA, StatusPass, 0},
		{"unsupported file system", syscall.ENOTSUP, StatusPass, 0},
		{"permission", &fs.PathError{Op: "getxattr", Path: "/usr/bin/ls", Err: syscall.EACCES}, StatusSkip, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := auditFileSUIDRoot(t)
			writeAuditFile(t, root, "/usr/bin/ls", "x", 0o755)
			capability := func(string) (bool, error) { return false, test.err }
			facts, result := auditFileSUIDFor(t, root, capability, auditSUIDDirLimit)
			if result.Status != test.want || len(result.Warnings) != test.warnings {
				t.Fatalf("facts = %+v, result = %+v", facts.SUID, result)
			}
			if test.want == StatusSkip && result.Summary != T("audit.skip.needs_root", "/usr/bin/ls") {
				t.Fatalf("summary = %q", result.Summary)
			}
		})
	}
}

func TestAuditFileSUIDCountsUnreadCapabilities(t *testing.T) {
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/usr/bin/ls", "x", 0o755)
	writeAuditFile(t, root, "/usr/bin/secret", "x", 0o700)
	capability := func(path string) (bool, error) {
		if filepath.Base(path) == "secret" {
			return false, syscall.EACCES
		}
		return false, syscall.ENODATA
	}
	_, result := auditFileSUIDFor(t, root, capability, auditSUIDDirLimit)
	if result.Status != StatusPass || len(result.Warnings) != 1 || result.Warnings[0] != T("audit.file.suid_unread", 1, "/usr/bin/secret") {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditFileSUIDWarnsWhenEveryCapabilityIsUnread(t *testing.T) {
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/usr/local/bin/rootme", "x", 0o755|os.ModeSetuid)
	capability := func(string) (bool, error) { return false, syscall.EACCES }
	_, result := auditFileSUIDFor(t, root, capability, auditSUIDDirLimit)
	if result.Status != StatusWarn || len(result.Warnings) != 1 {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditFileSUIDSkipsWithoutDpkg(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/usr/local/bin/rootme", "x", 0o755|os.ModeSetuid)
	_, result := auditFileSUIDFor(t, root, nil, auditSUIDDirLimit)
	if result.Status != StatusSkip || result.Summary != T("audit.file.suid_no_db") {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditSudoEscapeSyntaxForms(t *testing.T) {
	for _, test := range []struct {
		name     string
		sudoers  string
		included string
		judged   []string
		unknown  int
	}{
		{"list command without arguments", "alice ALL=(ALL) NOPASSWD: /usr/bin/vim\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"wildcard argument", "alice ALL=(ALL) NOPASSWD: /usr/bin/less /var/log/*\n", "", []string{"alice /usr/bin/less /var/log/*"}, 0},
		{"fixed arguments", "alice ALL=(ALL) NOPASSWD: /usr/bin/systemctl restart nginx\n", "", nil, 0},
		{"empty arguments", "alice ALL=(ALL) NOPASSWD: /usr/bin/python3 \"\"\n", "", nil, 0},
		{"negated command", "alice ALL=(ALL) NOPASSWD: /usr/bin/id, !/usr/bin/vim\n", "", nil, 0},
		{"command not in list", "alice ALL=(ALL) NOPASSWD: /usr/bin/id\n", "", nil, 0},
		{"question mark wildcard", "alice ALL=(root) NOPASSWD: /usr/bin/vim ?\n", "", []string{"alice /usr/bin/vim ?"}, 0},
		{"character class wildcard", "alice ALL=(root) NOPASSWD: /usr/bin/less /var/log/[a-z]og\n", "", []string{"alice /usr/bin/less /var/log/[a-z]og"}, 0},
		{"runs as another user only", "alice ALL=(bob) NOPASSWD: /usr/bin/vim\n", "", nil, 0},
		{"runs as root among others", "alice ALL=(bob, root) NOPASSWD: /usr/bin/vim\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"runs as uid 0", "alice ALL=(#0) NOPASSWD: /usr/bin/vim\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"sha256 digest before the command", "alice ALL=(root) NOPASSWD: sha256:3B8wQyhoHqxkKMDhRBMXyZ8mYBiGE+zCmo7HOs4xPIY= /bin/bash\n", "", []string{"alice /bin/bash"}, 0},
		{"digest with fixed arguments", "alice ALL=(root) NOPASSWD: sha512:0a1b2c /usr/bin/systemctl restart nginx\n", "", nil, 0},
		{"digest with a wildcard argument", "alice ALL=(root) NOPASSWD: sha512:0a1b2c /usr/bin/less /var/log/*\n", "", []string{"alice /usr/bin/less /var/log/*"}, 0},
		{"digest inside a Cmnd_Alias", "Cmnd_Alias SHELLS = sha224:abcd /bin/sh\nalice ALL = NOPASSWD: SHELLS\n", "", []string{"alice /bin/sh"}, 0},
		{"group only keeps the caller", "alice ALL=(:wheel) NOPASSWD: /usr/bin/vim\n", "", nil, 0},
		{"runas alias may hold root", "alice ALL=(OPS) NOPASSWD: /usr/bin/vim\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"runas list without root", "alice ALL=(ALL, !root) NOPASSWD: /usr/bin/vim\n", "", nil, 0},
		{"runas list without uid 0", "alice ALL=(ALL, !#0) NOPASSWD: /usr/bin/vim\n", "", nil, 0},
		{"runas root after an exclusion", "alice ALL=(!root, root) NOPASSWD: /usr/bin/vim\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"negated runas alias", "alice ALL=(ALL, !OPS) NOPASSWD: /usr/bin/vim\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"runas carries to the next command", "alice ALL=(bob) NOPASSWD: /usr/bin/vim, /usr/bin/less, (root) /usr/bin/find\n", "", []string{"alice /usr/bin/find"}, 0},
		{"alias with a trailing comment", "Cmnd_Alias EDITORS = /usr/bin/vim # editor\nalice ALL = NOPASSWD: EDITORS\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"trailing comment", "alice ALL=(#0) NOPASSWD: /usr/bin/vim # editor\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"list names in a comment", "alice ALL=(ALL) NOPASSWD: /usr/bin/id # vim, less, EDIT\n", "", nil, 0},
		{"tab before arguments", "alice ALL=(ALL) NOPASSWD: /usr/bin/less\t/var/log/*\n", "", []string{"alice /usr/bin/less /var/log/*"}, 0},
		{"tab after Cmnd_Alias", "Cmnd_Alias\tPAGER = /usr/bin/man\nalice ALL=(ALL) NOPASSWD: PAGER\n", "", []string{"alice /usr/bin/man"}, 0},
		{"Cmnd_Alias", "Cmnd_Alias EDIT = /usr/bin/id, /usr/bin/nano\nalice ALL=(ALL) NOPASSWD: EDIT\n", "", []string{"alice /usr/bin/nano"}, 0},
		{"alias to alias", "alice ALL=(ALL) NOPASSWD: OPS\nCmnd_Alias OPS = PAGERS, /usr/bin/id : PAGERS = /usr/bin/more\n", "", []string{"alice /usr/bin/more"}, 0},
		{"undefined alias", "alice ALL=(ALL) NOPASSWD: /usr/bin/vim, MISSING\nbob ALL=(ALL) NOPASSWD: /bin/sh\n", "", []string{"bob /bin/sh"}, 1},
		{"alias cycle", "Cmnd_Alias LOOP = LOOP\nalice ALL=(ALL) NOPASSWD: LOOP\n", "", nil, 1},
		{"line continuation", "alice ALL=(ALL) \\\n  NOPASSWD: /usr/bin/id, \\\n  /usr/bin/find\n", "", []string{"alice /usr/bin/find"}, 0},
		{"NOPASSWD then PASSWD", "alice ALL=(ALL) NOPASSWD: /usr/bin/vim, PASSWD: /usr/bin/less\n", "", []string{"alice /usr/bin/vim"}, 0},
		{"PASSWD then NOPASSWD", "alice ALL=(ALL) PASSWD: /usr/bin/vim, NOPASSWD: /usr/bin/less\n", "", []string{"alice /usr/bin/less"}, 0},
		{"SETENV and NOPASSWD", "alice ALL=(root, admin) SETENV: NOPASSWD: /usr/bin/env\n", "", []string{"alice /usr/bin/env"}, 0},
		{"group rule", "%deploy ALL=(ALL:ALL) NOPASSWD: /usr/bin/tar\n", "", []string{"%deploy /usr/bin/tar"}, 0},
		{"versioned interpreter", "alice ALL=(ALL) NOPASSWD: /usr/bin/python3.12\n", "", []string{"alice /usr/bin/python3.12"}, 0},
		{"NOPASSWD ALL", "alice ALL=(ALL) NOPASSWD: ALL\n", "", nil, 0},
		{"rule in sudoers.d", "@includedir /etc/sudoers.d\n", "ops ALL=(ALL) NOPASSWD: /usr/bin/docker\n", []string{"ops /usr/bin/docker"}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeAuditFile(t, root, "/etc/sudoers", "Defaults env_reset\n"+test.sudoers, 0o440)
			if test.included != "" {
				writeAuditFile(t, root, "/etc/sudoers.d/90-ops", test.included, 0o440)
			}
			sudoers, err := readSudoers(root)
			if err != nil {
				t.Fatal(err)
			}
			var judged []string
			for _, escape := range auditSudoEscapes(sudoers.Commands) {
				judged = append(judged, strings.TrimSpace(escape.User+" "+escape.Command+" "+escape.Args))
			}
			if !slices.Equal(judged, test.judged) || sudoers.UnknownAlias != test.unknown {
				t.Fatalf("judged = %q, unknown = %d, want %q, %d", judged, sudoers.UnknownAlias, test.judged, test.unknown)
			}
			result := auditSudoEscape(auditFacts{SudoCommands: sudoers.Commands, SudoUnknownAlias: sudoers.UnknownAlias})
			want := StatusPass
			if len(test.judged) > 0 {
				want = StatusWarn
			}
			if result.Status != want || result.Error != nil || len(result.Warnings) != min(test.unknown, 1) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestAuditSudoEscapeEvidence(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/etc/sudoers", "root ALL=(ALL:ALL) ALL\n@includedir /etc/sudoers.d\n", 0o440)
	writeAuditFile(t, root, "/etc/sudoers.d/90-ops", "# ops\n\nops ALL=(ALL) NOPASSWD: /usr/bin/vim\n", 0o440)
	facts := collectAuditFacts(context.Background(), auditSources{
		root:     root,
		listen:   func() ([]listenSocket, error) { return nil, nil },
		firewall: func(context.Context) (auditFirewall, error) { return auditFirewall{}, errAuditNoFirewallTool },
		owner:    func(fs.FileInfo) (uint32, bool) { return 0, false },
	})
	result := auditResultByID(t, evaluateAudit(facts), "user.sudo_escape")
	if result.Status != StatusWarn || result.Summary != T("audit.account.sudo_escape_bad", 1) || result.Error != nil {
		t.Fatalf("result = %+v", result)
	}
	if result.Next != "sudo grep -n NOPASSWD /etc/sudoers.d/90-ops" {
		t.Fatalf("next = %q", result.Next)
	}
	want := auditItem("/etc/sudoers.d/90-ops:3", []string{"ops", "(ALL) /usr/bin/vim"}, nil)
	if len(result.Evidence) != 1 || result.Evidence[0].Value != want {
		t.Fatalf("evidence = %+v", result.Evidence)
	}
	// 모든 명령을 허용하는 규칙은 user.sudo_nopass만 알린다.
	if nopass := auditResultByID(t, evaluateAudit(facts), "user.sudo_nopass"); nopass.Status != StatusPass {
		t.Fatalf("sudo_nopass = %+v", nopass)
	}
}

func TestAuditSudoEscapeSkipsWithoutSudoers(t *testing.T) {
	result := auditSudoEscape(auditFacts{SudoErr: fs.ErrPermission})
	if result.Status != StatusSkip || !strings.Contains(result.Summary, "/etc/sudoers") {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditSudoEscapeCommandsAreSorted(t *testing.T) {
	if !slices.IsSorted(auditSudoEscapeCommands) || len(slices.Compact(slices.Clone(auditSudoEscapeCommands))) != len(auditSudoEscapeCommands) {
		t.Fatalf("auditSudoEscapeCommands = %q", auditSudoEscapeCommands)
	}
}

// auditRootExecOwner는 이름이 "user-"로 시작하는 파일과 디렉터리만 uid 1000의 것으로 본다. 임시 파일은 테스트 사용자의 것이라 나머지는 root로 둔다.
func auditRootExecOwner(info fs.FileInfo) (uint32, bool) {
	if strings.HasPrefix(info.Name(), "user-") {
		return 1000, true
	}
	return 0, true
}

func auditRootExecFor(t *testing.T, root string) (auditFacts, Result) {
	t.Helper()
	facts := auditFacts{}
	collectAuditRootExec(auditSources{root: root, owner: auditRootExecOwner}, &facts)
	return facts, auditFileRootExec(facts)
}

func auditRootExecPaths(facts auditFacts) []string {
	var paths []string
	for _, target := range facts.RootExec.Targets {
		paths = append(paths, target.Path)
	}
	return paths
}

func TestAuditRootExecWritableCommandPath(t *testing.T) {
	for _, test := range []struct {
		command string
		path    string
		ok      bool
	}{
		{"/usr/local/bin/backup", "/usr/local/bin/backup", true},
		{"/usr/local/bin/backup --full /srv >/dev/null 2>&1", "/usr/local/bin/backup", true},
		{"/usr/local/bin/backup\t--full", "/usr/local/bin/backup", true},
		{`"/opt/my app/run" --now`, "/opt/my app/run", true},
		{`'/opt/my app/run'`, "/opt/my app/run", true},
		{`"/opt/unterminated`, "", false},
		{"sh -c '/usr/local/bin/backup'", "", false},
		{"cd /srv && ./run", "", false},
		{"backup", "", false},
		{"$HOME/bin/run", "", false},
		{"/opt/${APP}/run", "", false},
		{"/opt/app/%i", "", false},
		{"/usr/bin/x $HOME", "/usr/bin/x", true},
		{"", "", false},
	} {
		path, ok := auditRootExecCommandPath(test.command)
		if path != test.path || ok != test.ok {
			t.Errorf("%q = %q, %v, want %q, %v", test.command, path, ok, test.path, test.ok)
		}
	}
}

func TestAuditRootExecWritableCommandForms(t *testing.T) {
	for _, test := range []struct {
		name     string
		path     string
		content  string
		judged   []string
		unjudged []string
	}{
		{"crontab absolute path", "/etc/crontab", "17 * * * * root /opt/a/run\n", []string{"/opt/a/run"}, nil},
		{"crontab arguments", "/etc/crontab", "17 * * * * root /opt/a/run --full >/dev/null 2>&1\n", []string{"/opt/a/run"}, nil},
		{"crontab environment line", "/etc/crontab", "SHELL=/bin/sh\nPATH=/usr/bin:/bin\nMAILTO=root\n# comment\n\n17 * * * * root /opt/a/run\n", []string{"/opt/a/run"}, nil},
		{"cron.d reboot", "/etc/cron.d/app", "@reboot root /opt/a/run\n", []string{"/opt/a/run"}, nil},
		{"cron.d other user", "/etc/cron.d/app", "* * * * * www-data /opt/a/run\n@daily nobody /opt/b/run\n", nil, nil},
		{"cron.d quoted path", "/etc/cron.d/app", "* * * * * root \"/opt/my app/run\" now\n", []string{"/opt/my app/run"}, nil},
		{"cron.d shell wrapper", "/etc/cron.d/app", "* * * * * root sh -c '/opt/a/run'\n", nil, []string{"/etc/cron.d/app:1"}},
		{"cron.d relative command", "/etc/cron.d/app", "* * * * * root run-parts /etc/x\n", nil, []string{"/etc/cron.d/app:1"}},
		{"cron.d variable", "/etc/cron.d/app", "* * * * * root $HOME/run\n", nil, []string{"/etc/cron.d/app:1"}},
		{"cron.d missing file", "/etc/cron.d/app", "* * * * * root /opt/none/run\n", nil, []string{"/etc/cron.d/app:1"}},
		{"debian root crontab", "/var/spool/cron/crontabs/root", "MAILTO=\"\"\n*/5 * * * * /opt/a/run\n", []string{"/opt/a/run"}, nil},
		{"rhel root crontab", "/var/spool/cron/root", "@hourly /opt/a/run\n", []string{"/opt/a/run"}, nil},
		{"unit without User", "/etc/systemd/system/app.service", "[Unit]\nDescription=x\n[Service]\nExecStart=/opt/a/run --serve\n", []string{"/opt/a/run"}, nil},
		{"unit User=root", "/etc/systemd/system/app.service", "[Service]\nUser=root\nExecStart=/opt/a/run\n", []string{"/opt/a/run"}, nil},
		{"unit User=0", "/etc/systemd/system/app.service", "[Service]\nUser=0\nExecStart=/opt/a/run\n", []string{"/opt/a/run"}, nil},
		{"unit User=www-data", "/etc/systemd/system/app.service", "[Service]\nExecStart=/opt/a/run\nUser=www-data\n", nil, nil},
		{"unit prefixes", "/etc/systemd/system/app.service", "[Service]\nExecStartPre=-/opt/a/run\nExecStartPost=@/opt/b/run b\nExecStop=+/opt/c/run\nExecStopPost=!/opt/d/run\nExecReload=:/opt/e/run\n",
			[]string{"/opt/a/run", "/opt/b/run", "/opt/c/run", "/opt/d/run", "/opt/e/run"}, nil},
		{"unit stacked prefixes", "/etc/systemd/system/app.service", "[Service]\nExecStart=-+/opt/a/run\nExecStartPre=!!/opt/b/run\n", []string{"/opt/a/run", "/opt/b/run"}, nil},
		{"unit reset and wrapper", "/etc/systemd/system/app.service", "[Service]\nExecStart=\nExecStart=/bin/sh -c 'exec /opt/a/run'\nExecStartPre=sh -c true\n",
			[]string{"/bin/sh"}, []string{"/etc/systemd/system/app.service:4"}},
		{"unit specifier", "/etc/systemd/system/app.service", "[Service]\nExecStart=/opt/%i/run\n", nil, []string{"/etc/systemd/system/app.service:2"}},
		{"unit outside Service", "/etc/systemd/system/app.service", "[Unit]\nExecStart=/opt/a/run\n", nil, nil},
		{"timer is not read", "/etc/systemd/system/app.timer", "[Service]\nExecStart=/opt/a/run\n", nil, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for _, path := range []string{"/opt/a/run", "/opt/b/run", "/opt/c/run", "/opt/d/run", "/opt/e/run", "/opt/my app/run", "/bin/sh"} {
				writeAuditFile(t, root, path, "x", 0o755)
			}
			writeAuditFile(t, root, test.path, test.content, 0o644)
			facts, result := auditRootExecFor(t, root)
			if paths := auditRootExecPaths(facts); !slices.Equal(paths, test.judged) || !slices.Equal(facts.RootExec.Unjudged, test.unjudged) {
				t.Fatalf("judged = %q, unjudged = %q, want %q, %q", paths, facts.RootExec.Unjudged, test.judged, test.unjudged)
			}
			if result.Status != StatusPass || result.Summary != T("audit.file.root_exec_ok", len(test.judged)) || len(result.Warnings) != min(len(test.unjudged), 1) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestAuditRootExecWritableStatus(t *testing.T) {
	for _, test := range []struct {
		name   string
		target string
		mode   fs.FileMode
		dir    fs.FileMode
		want   Status
		note   string
	}{
		{"world-writable file", "/opt/app/run", 0o757, 0o755, StatusFail, T("audit.file.root_exec_file_world")},
		{"world-writable parent", "/opt/app/run", 0o755, 0o777, StatusFail, T("audit.file.root_exec_dir_world", "/opt/app")},
		{"sticky world-writable parent", "/opt/app/run", 0o755, 0o777 | fs.ModeSticky, StatusFail, T("audit.file.root_exec_dir_world", "/opt/app")},
		{"owner is not root", "/opt/app/user-run", 0o755, 0o755, StatusFail, T("audit.file.root_exec_file_owner", 1000)},
		{"parent owner is not root", "/opt/user-app/run", 0o755, 0o755, StatusFail, T("audit.file.root_exec_dir_owner", "/opt/user-app", 1000)},
		{"group-writable file", "/opt/app/run", 0o775, 0o755, StatusWarn, T("audit.file.root_exec_file_group")},
		{"group-writable parent", "/opt/app/run", 0o755, 0o775, StatusWarn, T("audit.file.root_exec_dir_group", "/opt/app")},
		{"no problem", "/opt/app/run", 0o755, 0o755, StatusPass, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeAuditFile(t, root, test.target, "x", test.mode)
			if err := os.Chmod(filepath.Join(root, filepath.Dir(test.target)), test.dir); err != nil {
				t.Fatal(err)
			}
			writeAuditFile(t, root, "/etc/crontab", "SHELL=/bin/sh\n\n17 * * * * root "+test.target+" --run\n", 0o644)
			_, result := auditRootExecFor(t, root)
			if result.Status != test.want || result.Probe != "audit.file.root_exec" {
				t.Fatalf("result = %+v", result)
			}
			if test.want == StatusPass {
				if result.Summary != T("audit.file.root_exec_ok", 1) || result.Evidence != nil || result.Error != nil || result.Next != "" {
					t.Fatalf("result = %+v", result)
				}
				return
			}
			if (result.Error != nil) != (test.want == StatusFail) || (result.Error != nil && result.Error.Kind != "permission") {
				t.Fatalf("error = %+v", result.Error)
			}
			if result.Next != "ls -ld "+test.target {
				t.Fatalf("next = %q", result.Next)
			}
			info, err := os.Stat(filepath.Join(root, test.target))
			if err != nil {
				t.Fatal(err)
			}
			value := result.Evidence[0].Value
			for _, want := range []string{test.target, "/etc/crontab:3", info.Mode().String(), test.note} {
				if !strings.Contains(value, want) {
					t.Fatalf("evidence %q lacks %q", value, want)
				}
			}
		})
	}
}

func TestAuditRootExecWritableOwnerUnknown(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/opt/app/user-run", "x", 0o755)
	writeAuditFile(t, root, "/etc/crontab", "* * * * * root /opt/app/user-run\n", 0o644)
	for _, owner := range []func(fs.FileInfo) (uint32, bool){nil, func(fs.FileInfo) (uint32, bool) { return 0, false }} {
		facts := auditFacts{}
		collectAuditRootExec(auditSources{root: root, owner: owner}, &facts)
		if result := auditFileRootExec(facts); result.Status != StatusPass {
			t.Fatalf("result = %+v", result)
		}
	}
}

func TestAuditRootExecWritableMissingTargetsWarn(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/opt/app/run", "x", 0o755)
	writeAuditFile(t, root, "/etc/crontab", "* * * * * root /opt/app/run\n* * * * * root /opt/gone/run\n", 0o644)
	writeAuditFile(t, root, "/etc/systemd/system/app.service", "[Service]\nExecStart=/opt/gone/serve\nExecStartPre=cd /srv\n", 0o644)
	_, result := auditRootExecFor(t, root)
	want := T("audit.file.root_exec_unjudged", 3, "/etc/crontab:2, /etc/systemd/system/app.service:2, /etc/systemd/system/app.service:3")
	if result.Status != StatusPass || result.Summary != T("audit.file.root_exec_ok", 1) || len(result.Warnings) != 1 || result.Warnings[0] != want {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditRootExecWritableResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/opt/real/run", "x", 0o757)
	writeAuditFile(t, root, "/usr/local/bin/keep", "x", 0o755)
	// 절대 경로 symlink도 호스트 경로로 풀어야 한다. 그대로 따라가면 임시 root 밖을 본다.
	if err := os.Symlink("/opt/real/run", filepath.Join(root, "usr/local/bin/run")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../bin/run", filepath.Join(root, "usr/local/bin/relative")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/opt", filepath.Join(root, "srv")); err != nil {
		t.Fatal(err)
	}
	writeAuditFile(t, root, "/lib/systemd/system/app.service", "[Service]\nExecStart=/usr/local/bin/relative\n", 0o644)
	if err := os.MkdirAll(filepath.Join(root, "etc/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/lib/systemd/system/app.service", filepath.Join(root, "etc/systemd/system/app.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(root, "etc/systemd/system/masked.service")); err != nil {
		t.Fatal(err)
	}
	writeAuditFile(t, root, "/etc/crontab", "* * * * * root /usr/local/bin/run\n* * * * * root /srv/real/run\n* * * * * root /usr/local/bin/keep\n", 0o644)
	facts, result := auditRootExecFor(t, root)
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, []string{"/opt/real/run", "/usr/local/bin/keep"}) || len(facts.RootExec.Unjudged) != 0 {
		t.Fatalf("paths = %q, unjudged = %q", paths, facts.RootExec.Unjudged)
	}
	if result.Status != StatusFail || result.Summary != T("audit.file.root_exec_bad", 1, 2) || result.Next != "ls -ld /opt/real/run" {
		t.Fatalf("result = %+v", result)
	}
	// 같은 대상은 처음 나온 작업으로 한 번만 보인다.
	if value := result.Evidence[0].Value; strings.Count(value, "/opt/real/run") != 1 || !strings.Contains(value, "/etc/crontab:1") || strings.Contains(value, "/etc/crontab:2") || strings.Contains(value, "app.service") {
		t.Fatalf("evidence = %q", value)
	}
}

func TestAuditRootExecWritableSymlinkLoop(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "opt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/opt/b", filepath.Join(root, "opt/a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/opt/a", filepath.Join(root, "opt/b")); err != nil {
		t.Fatal(err)
	}
	writeAuditFile(t, root, "/etc/crontab", "* * * * * root /opt/a\n", 0o644)
	if facts, _ := auditRootExecFor(t, root); len(facts.RootExec.Unjudged) != 1 {
		t.Fatalf("root exec = %+v", facts.RootExec)
	}
}

func TestAuditRootExecWritableCronDirectoryScripts(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/etc/cron.daily/logrotate", "#!/bin/sh\n", 0o755)
	writeAuditFile(t, root, "/etc/cron.daily/user-backup", "#!/bin/sh\n", 0o755)
	writeAuditFile(t, root, "/etc/cron.daily/.placeholder", "", 0o644)
	writeAuditFile(t, root, "/etc/cron.weekly/README", "", 0o644)
	writeAuditFile(t, root, "/etc/cron.hourly/sub/x", "", 0o755)
	facts, result := auditRootExecFor(t, root)
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, []string{"/etc/cron.daily/logrotate", "/etc/cron.daily/user-backup"}) {
		t.Fatalf("paths = %q", paths)
	}
	if result.Status != StatusFail || result.Next != "ls -ld /etc/cron.daily/user-backup" || !strings.Contains(result.Evidence[0].Value, T("audit.file.root_exec_file_owner", 1000)) {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditRootExecWritableSkipsWithoutSources(t *testing.T) {
	_, result := auditRootExecFor(t, t.TempDir())
	if result.Status != StatusSkip || result.Summary != T("audit.file.root_exec_none") {
		t.Fatalf("result = %+v", result)
	}
	if result := auditFileRootExec(auditFacts{RootExec: auditRootExec{Unread: []string{"/var/spool/cron/crontabs/root"}, UnreadErr: fs.ErrPermission}}); result.Status != StatusSkip ||
		result.Summary != T("audit.skip.needs_root", "/var/spool/cron/crontabs/root") {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditRootExecWritableOnlyUnreadSkips(t *testing.T) {
	result := auditFileRootExec(auditFacts{RootExec: auditRootExec{Found: true, Unread: []string{"/var/spool/cron/crontabs/root"}, UnreadErr: fs.ErrPermission}})
	if result.Status != StatusSkip || len(result.Warnings) != 1 || result.Warnings[0] != T("audit.file.root_exec_unread", 1, "/var/spool/cron/crontabs/root") {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditKernelLSMAppArmorProfiles(t *testing.T) {
	const list = "capability,yama,apparmor\n"
	for _, test := range []struct {
		name     string
		profiles string
		readable bool
		want     Status
		warnings int
	}{
		{"an enforce profile", "/usr/sbin/cupsd (enforce)\nfirefox (complain)\n", true, StatusPass, 0},
		{"complain profiles only", "firefox (complain)\nsnap.x (unconfined)\n", true, StatusWarn, 0},
		{"no profile", "\n", true, StatusWarn, 0},
		{"profile list unreadable", "", false, StatusSkip, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := map[string]string{auditLSMPath: list, auditAppArmorPath: "Y\n"}
			if test.readable {
				files[auditAppArmorProfilesPath] = test.profiles
			}
			result := auditKernelLSMFor(t, files)
			if result.Status != test.want || len(result.Warnings) != test.warnings {
				t.Fatalf("result = %+v", result)
			}
			if test.want == StatusSkip && !strings.Contains(result.Summary, auditAppArmorProfilesPath) {
				t.Fatalf("summary = %q", result.Summary)
			}
			if test.want == StatusWarn && (!strings.Contains(result.Summary, T("audit.kernel.lsm_apparmor_no_enforce")) || result.Next != "aa-status") {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestAuditFileSUIDFollowsSymlinkEntries(t *testing.T) {
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/opt/maint", "x", 0o755|os.ModeSetuid)
	writeAuditFile(t, root, "/opt/plain", "x", 0o755)
	if err := os.MkdirAll(filepath.Join(root, "usr/local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"maint": "/opt/maint", "again": "../../../opt/maint", "plain": "/opt/plain", "gone": "/opt/missing"} {
		if err := os.Symlink(target, filepath.Join(root, "usr/local/bin", link)); err != nil {
			t.Fatal(err)
		}
	}
	facts, result := auditFileSUIDFor(t, root, nil, auditSUIDDirLimit)
	if len(facts.SUID.Files) != 1 || facts.SUID.Files[0].Path != "/opt/maint" || !strings.HasPrefix(facts.SUID.Files[0].Link, "/usr/local/bin/") {
		t.Fatalf("files = %+v", facts.SUID.Files)
	}
	if result.Status != StatusWarn || !strings.Contains(result.Evidence[0].Value, " -> /opt/maint") {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditFileSUIDUnreadablePathDirectoryWarns(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/usr/bin/passwd", "x", 0o755|os.ModeSetuid)
	writeAuditFile(t, root, "/usr/local/sbin/x", "x", 0o755)
	closed := filepath.Join(root, "usr/local")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	facts, result := auditFileSUIDFor(t, root, nil, auditSUIDDirLimit)
	if len(facts.SUID.Unread) == 0 || result.Status != StatusPass || len(result.Warnings) != 1 {
		t.Fatalf("unread = %q, result = %+v", facts.SUID.Unread, result)
	}
}

func TestAuditRootExecWritableChecksEveryDirectoryOnThePath(t *testing.T) {
	for _, test := range []struct {
		name   string
		setup  func(t *testing.T, root string)
		target string
		note   string
	}{
		{"writable grandparent", func(t *testing.T, root string) {
			writeAuditFile(t, root, "/opt/job/run", "x", 0o755)
			if err := os.Chmod(filepath.Join(root, "opt"), 0o777); err != nil {
				t.Fatal(err)
			}
		}, "/opt/job/run", T("audit.file.root_exec_dir_world", "/opt")},
		{"writable directory that holds the symlink", func(t *testing.T, root string) {
			writeAuditFile(t, root, "/opt/secure/job", "x", 0o755)
			if err := os.MkdirAll(filepath.Join(root, "srv/links"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/opt/secure/job", filepath.Join(root, "srv/links/job")); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(root, "srv/links"), 0o777); err != nil {
				t.Fatal(err)
			}
		}, "/srv/links/job", T("audit.file.root_exec_dir_world", "/srv/links")},
		{"grandparent owned by another user", func(t *testing.T, root string) {
			writeAuditFile(t, root, "/user-home/app/run", "x", 0o755)
		}, "/user-home/app/run", T("audit.file.root_exec_dir_owner", "/user-home", 1000)},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			test.setup(t, root)
			writeAuditFile(t, root, "/etc/crontab", "* * * * * root "+test.target+"\n", 0o644)
			_, result := auditRootExecFor(t, root)
			if result.Status != StatusFail || !strings.Contains(result.Evidence[0].Value, test.note) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestAuditRootExecWritableEmptyExecStartResets(t *testing.T) {
	unit := "[Service]\nExecStartPre=/opt/pre\nExecStart=/opt/old\nExecStart=\nExecStart=/usr/bin/safe\n"
	if paths := auditRootExecUnitPaths(auditRootExecFragment{Path: "/etc/systemd/system/a.service", Text: unit}); !slices.Equal(paths, []string{"/opt/pre", "/usr/bin/safe"}) {
		t.Fatalf("commands = %q", paths)
	}
}

func TestAuditRootExecWritableCronDirectorySkipsNonExecutable(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, root, "/etc/cron.daily/logrotate", "#!/bin/sh\n", 0o755)
	writeAuditFile(t, root, "/etc/cron.daily/notes.txt", "memo", 0o666)
	facts, result := auditRootExecFor(t, root)
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, []string{"/etc/cron.daily/logrotate"}) || result.Status != StatusPass {
		t.Fatalf("paths = %q, result = %+v", paths, result)
	}
}

func auditRootExecUnitPaths(fragments ...auditRootExecFragment) []string {
	var paths []string
	for _, command := range auditRootExecUnit(fragments) {
		paths = append(paths, command.Command)
	}
	return paths
}

func TestAuditFileSUIDPartialDirectoryReadWarns(t *testing.T) {
	root := auditFileSUIDRoot(t)
	writeAuditFile(t, root, "/usr/bin/passwd", "x", 0o755|os.ModeSetuid)
	writeAuditFile(t, root, "/usr/bin/rootme", "x", 0o755|os.ModeSetuid)
	entries, err := os.ReadDir(filepath.Join(root, "usr/bin"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %v, err = %v", entries, err)
	}
	facts := auditFacts{}
	// 두 항목 가운데 하나만 돌려주고 읽기 오류가 난 디렉터리다.
	collectAuditSUIDEntries(auditSources{root: root}, &facts.SUID, "/usr/bin", entries[:1], syscall.EIO, auditSUIDDirLimit)
	result := auditFileSUID(facts)
	if len(facts.SUID.Files) != 1 || !slices.Equal(facts.SUID.Unread, []string{"/usr/bin"}) {
		t.Fatalf("files = %+v, unread = %q", facts.SUID.Files, facts.SUID.Unread)
	}
	if len(result.Warnings) != 1 || result.Warnings[0] != T("audit.file.suid_unread", 1, "/usr/bin") {
		t.Fatalf("result = %+v", result)
	}
}

func TestAuditFileSUIDAsksRPMWithoutDpkg(t *testing.T) {
	for _, test := range []struct {
		name   string
		rpmDB  bool
		owner  func(string) (string, error)
		want   Status
		reason string
	}{
		{"file outside packages", true, func(path string) (string, error) {
			if filepath.Base(path) == "passwd" {
				return "passwd", nil
			}
			return "", nil
		}, StatusWarn, ""},
		{"every file in a package", true, func(string) (string, error) { return "shadow-utils", nil }, StatusPass, ""},
		{"rpm cannot answer", true, func(string) (string, error) { return "", syscall.EAGAIN }, StatusSkip, ""},
		{"no rpm records", false, func(string) (string, error) { return "x", nil }, StatusSkip, T("audit.file.suid_no_db")},
		{"no rpm tool", true, nil, StatusSkip, T("audit.file.suid_no_db")},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if test.rpmDB {
				writeAuditFile(t, root, "/var/lib/rpm/rpmdb.sqlite", "", 0o644)
			}
			writeAuditFile(t, root, "/usr/bin/passwd", "x", 0o755|os.ModeSetuid)
			writeAuditFile(t, root, "/usr/local/bin/rootme", "x", 0o755|os.ModeSetuid)
			sources := auditSources{root: root, euid: 1000, rpmOwner: test.owner}
			facts := auditFacts{}
			facts.PathDirs, _, _ = auditPathEntries(sources)
			collectAuditSUID(sources, &facts, auditSUIDDirLimit)
			result := auditFileSUID(facts)
			if result.Status != test.want || (test.reason != "" && result.Summary != test.reason) {
				t.Fatalf("result = %+v", result)
			}
			if test.want == StatusWarn && (result.Summary != T("audit.file.suid_bad", 1) || !strings.Contains(result.Evidence[0].Value, "/usr/local/bin/rootme")) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestAuditFileSUIDParsesRPMOwner(t *testing.T) {
	for _, test := range []struct {
		output string
		err    error
		want   string
		fails  bool
	}{
		{"shadow-utils\n", nil, "shadow-utils", false},
		{"pam\npam\n", nil, "pam", false},
		{"file /usr/local/bin/rootme is not owned by any package\n", syscall.EPERM, "", false},
		{"error: file /x: No such file or directory\n", syscall.EPERM, "", true},
		{"", nil, "", true},
	} {
		got, err := parseRPMOwner(test.output, test.err)
		if got != test.want || (err != nil) != test.fails {
			t.Errorf("parseRPMOwner(%q, %v) = %q, %v", test.output, test.err, got, err)
		}
	}
}

func TestAuditRootExecWritableInterpreterScript(t *testing.T) {
	for _, test := range []struct {
		command string
		want    string
		found   bool
	}{
		{"/usr/bin/python3 /opt/job.py --all", "/opt/job.py", true},
		{"/usr/bin/python3.12 -u /opt/job.py", "/opt/job.py", true},
		{"/usr/bin/python3 -W ignore /opt/job.py", "/opt/job.py", true},
		{"/usr/bin/python3 -O /opt/job.py", "/opt/job.py", true},
		{"/usr/bin/ruby -I lib /opt/job.rb", "/opt/job.rb", true},
		{"/usr/bin/node --require dotenv/config /opt/job.js", "/opt/job.js", true},
		{"/bin/bash -o pipefail /opt/run.sh", "/opt/run.sh", true},
		{"/bin/bash -C /opt/run.sh", "/opt/run.sh", true},
		{"/usr/bin/perl -I /opt/lib /opt/job.pl", "/opt/job.pl", true},
		{"/bin/bash --rcfile /opt/rc -i /opt/run.sh", "/opt/run.sh", true},
		{"/bin/sh /opt/run.sh >> /var/log/run.log 2>&1", "/opt/run.sh", true},
		{"/usr/bin/perl \"/opt/my job.pl\"", "/opt/my job.pl", true},
		{"/bin/sh -c /opt/run.sh", "", false},
		{"/usr/bin/python3 -m http.server", "", false},
		{"/usr/bin/python3 job.py", "", false},
		{"/usr/bin/python3 $HOME/job.py", "", false},
		{"/usr/bin/rsync /opt/a /opt/b", "", false},
		{"/usr/bin/python3", "", false},
	} {
		got, found := auditRootExecScript(test.command)
		if got != test.want || found != test.found {
			t.Errorf("auditRootExecScript(%q) = %q, %t", test.command, got, found)
		}
	}
	root := t.TempDir()
	writeAuditFile(t, root, "/usr/bin/python3", "x", 0o755)
	writeAuditFile(t, root, "/opt/job.py", "x", 0o646)
	writeAuditFile(t, root, "/etc/crontab", "0 3 * * * root /usr/bin/python3 /opt/job.py\n", 0o644)
	facts, result := auditRootExecFor(t, root)
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, []string{"/usr/bin/python3", "/opt/job.py"}) {
		t.Fatalf("paths = %q", paths)
	}
	if result.Status != StatusFail || !strings.Contains(result.Evidence[0].Value, "/opt/job.py") {
		t.Fatalf("result = %+v", result)
	}
}

// bash -i는 스크립트보다 --rcfile의 파일을 먼저 실행한다. 그 파일도 root가 실행하는 대상이다.
func TestAuditRootExecWritableBashInitFile(t *testing.T) {
	for _, test := range []struct {
		command string
		want    []string
	}{
		{"/bin/bash --rcfile /opt/rc -i /opt/run.sh", []string{"/opt/rc"}},
		{"/bin/bash --init-file /opt/rc -O extglob -i /opt/run.sh", []string{"/opt/rc"}},
		{"/bin/bash /opt/run.sh --rcfile /opt/rc", nil},
		{"/bin/bash --rcfile rc -i /opt/run.sh", nil},
		{"/bin/sh --rcfile /opt/rc /opt/run.sh", nil},
		{"/bin/bash --rcfile /opt/rc /opt/run.sh", nil},
		{"/bin/bash --init-file /opt/rc -O extglob /opt/run.sh", nil},
		{"/bin/bash --rcfile /opt/rc -il /opt/run.sh", []string{"/opt/rc"}},
		{"/bin/bash --rcfile /opt/rc /opt/run.sh -i", nil},
	} {
		if got := auditRootExecInitFiles(test.command); !slices.Equal(got, test.want) {
			t.Errorf("auditRootExecInitFiles(%q) = %q, want %q", test.command, got, test.want)
		}
	}
	root := t.TempDir()
	writeAuditFile(t, root, "/bin/bash", "x", 0o755)
	writeAuditFile(t, root, "/opt/run.sh", "x", 0o755)
	writeAuditFile(t, root, "/opt/rc", "x", 0o646)
	writeAuditFile(t, root, "/etc/crontab", "0 3 * * * root /bin/bash --rcfile /opt/rc -i /opt/run.sh\n", 0o644)
	facts, result := auditRootExecFor(t, root)
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, []string{"/bin/bash", "/opt/run.sh", "/opt/rc"}) {
		t.Fatalf("paths = %q", paths)
	}
	if result.Status != StatusFail || !strings.Contains(result.Evidence[0].Value, "/opt/rc") {
		t.Fatalf("result = %+v", result)
	}
	// -i가 없으면 bash는 /opt/rc를 읽지 않는다. 쓸 수 있어도 root가 실행하는 파일이 아니다.
	writeAuditFile(t, root, "/etc/crontab", "0 3 * * * root /bin/bash --rcfile /opt/rc /opt/run.sh\n", 0o644)
	facts, result = auditRootExecFor(t, root)
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, []string{"/bin/bash", "/opt/run.sh"}) || result.Status != StatusPass {
		t.Fatalf("paths = %q, result = %+v", paths, result)
	}
}

func TestAuditRootExecWritableUnitFragments(t *testing.T) {
	main := auditRootExecFragment{Path: "/etc/systemd/system/a.service", Text: "[Service]\nExecStart=/opt/main\nExecStartPre=/opt/pre\n"}
	for _, test := range []struct {
		name   string
		dropin string
		want   []string
	}{
		{"drop-in adds a command", "[Service]\nExecStartPost=/opt/post\n", []string{"/opt/main", "/opt/pre", "/opt/post"}},
		{"drop-in resets and replaces", "[Service]\nExecStart=\nExecStart=/opt/new\n", []string{"/opt/pre", "/opt/new"}},
		{"drop-in makes the unit non-root", "[Service]\nUser=app\n", nil},
		{"privileged commands stay in a non-root unit", "[Service]\nUser=app\nExecStartPre=+/opt/plus\nExecStartPre=!/opt/bang\nExecStartPre=!!/opt/both\nExecStartPre=-/opt/minus\n", []string{"/opt/plus", "/opt/bang"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			paths := auditRootExecUnitPaths(main, auditRootExecFragment{Path: "/etc/systemd/system/a.service.d/10.conf", Text: test.dropin})
			if !slices.Equal(paths, test.want) {
				t.Fatalf("paths = %q, want %q", paths, test.want)
			}
		})
	}
}

func TestAuditRootExecWritableReadsDropIns(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"/opt/main", "/opt/first", "/opt/second", "/opt/packaged", "/opt/extra"} {
		writeAuditFile(t, root, path, "x", 0o755)
	}
	writeAuditFile(t, root, "/etc/systemd/system/a.service", "[Service]\nExecStart=/opt/main\n", 0o644)
	writeAuditFile(t, root, "/etc/systemd/system/a.service.d/20-second.conf", "[Service]\nExecStartPost=/opt/second\n", 0o644)
	writeAuditFile(t, root, "/etc/systemd/system/a.service.d/10-first.conf", "[Service]\nExecStartPost=/opt/first\n", 0o644)
	writeAuditFile(t, root, "/etc/systemd/system/a.service.d/notes.txt", "[Service]\nExecStartPost=/opt/ignored\n", 0o644)
	// 본문이 패키지 디렉터리에 있고 /etc에는 drop-in만 있는 unit이다.
	writeAuditFile(t, root, "/usr/lib/systemd/system/b.service", "[Service]\nExecStart=/opt/packaged\n", 0o644)
	writeAuditFile(t, root, "/etc/systemd/system/b.service.d/override.conf", "[Service]\nExecStartPre=/opt/extra\n", 0o644)
	writeAuditFile(t, root, "/etc/systemd/system/c.service.d/override.conf", "[Service]\nExecStartPre=/opt/orphan\n", 0o644)
	facts, result := auditRootExecFor(t, root)
	want := []string{"/opt/main", "/opt/first", "/opt/second", "/opt/packaged", "/opt/extra"}
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, want) || result.Status != StatusPass || len(facts.RootExec.Unjudged) != 0 {
		t.Fatalf("paths = %q, unjudged = %q, result = %+v", paths, facts.RootExec.Unjudged, result)
	}
	if job := facts.RootExec.Targets[1].Job; job != "/etc/systemd/system/a.service.d/10-first.conf:2" {
		t.Fatalf("job = %q", job)
	}
}

func TestAuditRootExecWritableRunPartsNames(t *testing.T) {
	for _, test := range []struct {
		name   string
		debian bool
		want   bool
	}{
		{"logrotate", true, true}, {"0anacron", true, true}, {"apt-compat", true, true},
		{"backup.sh", true, false}, {"job.dpkg-old", true, false}, {".placeholder", true, false},
		{"backup.sh", false, true}, {"job.rpmsave", false, false}, {"job~", false, false}, {".placeholder", false, false},
	} {
		if got := auditRunPartsRuns(test.name, test.debian); got != test.want {
			t.Errorf("auditRunPartsRuns(%q, %t) = %t", test.name, test.debian, got)
		}
	}
	root := t.TempDir()
	writeAuditFile(t, root, "/etc/debian_version", "13\n", 0o644)
	writeAuditFile(t, root, "/etc/cron.daily/logrotate", "#!/bin/sh\n", 0o755)
	writeAuditFile(t, root, "/etc/cron.daily/backup.sh", "#!/bin/sh\n", 0o777)
	facts, result := auditRootExecFor(t, root)
	if paths := auditRootExecPaths(facts); !slices.Equal(paths, []string{"/etc/cron.daily/logrotate"}) || result.Status != StatusPass {
		t.Fatalf("paths = %q, result = %+v", paths, result)
	}
}

func TestAuditKernelLSMUnreadProfilesPassWithEnforcingSELinux(t *testing.T) {
	result := auditKernelLSMFor(t, map[string]string{auditLSMPath: "capability,apparmor,selinux\n", auditAppArmorPath: "Y\n", auditSELinuxPath: "1\n"})
	if result.Status != StatusPass || result.Summary != T("audit.kernel.lsm_ok", "selinux") || len(result.Warnings) != 0 {
		t.Fatalf("result = %+v", result)
	}
}
