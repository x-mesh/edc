package edc

import (
	"context"
	"debug/buildinfo"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
)

const (
	fileExecMaxNeeded = 50
	// fileExecMaxText는 파일에서 읽은 문자열 하나를 화면과 JSON에 싣는 길이 상한이다.
	fileExecMaxText = 256
	// fileExecMaxInterpreter와 fileExecMaxDynamic은 파일이 정하는 크기를 메모리에 올리기 전의 상한이다.
	fileExecMaxInterpreter = 4096
	fileExecMaxDynamic     = 1 << 20
)

var fileExecInspector = fileInspector{
	Name:  "exec",
	Order: 300,
	Applies: func(f *fileFacts) bool {
		return f.Type == "elf" || f.Type == "macho"
	},
	Inspect: fileExecInspect,
}

func init() { registerFileInspector(fileExecInspector) }

// fileExecInfo는 형식 하나를 읽은 결과다.
type fileExecInfo struct {
	format, arch, kind, linkage, interpreter, byteOrder string
	arches                                              []string
	bits                                                int
	needed                                              []string
	// notes는 형식은 읽었지만 일부 값을 읽지 못한 이유다. 경고로 올린다.
	notes []string
}

// fileExecClean은 파일에서 나온 문자열의 제어 문자를 지우고 길이를 줄인다.
func fileExecClean(raw string) string {
	text := viewSanitize(raw)
	if runes := []rune(text); len(runes) > fileExecMaxText {
		return string(runes[:fileExecMaxText]) + "…"
	}
	return text
}

// fileExecCapLibraries는 보여 줄 라이브러리를 상한까지 자르고 전체 개수를 함께 돌려준다.
func fileExecCapLibraries(libraries []string) (shown []string, total int) {
	total = len(libraries)
	shown = make([]string, 0, min(total, fileExecMaxNeeded))
	for _, name := range libraries {
		if len(shown) == fileExecMaxNeeded {
			break
		}
		shown = append(shown, fileExecClean(name))
	}
	return shown, total
}

func fileExecInspect(ctx context.Context, f *fileFacts) fileOutput {
	file, err := fileOpenRegular(f)
	if err != nil {
		return fileExecUnreadable(err)
	}
	defer file.Close()

	var info fileExecInfo
	if f.Type == "elf" {
		err = fileExecSafely(func() error { return fileExecParseELF(file, &info) })
	} else {
		err = fileExecSafely(func() error { return fileExecParseMachO(file, f.Head, &info) })
	}
	if err != nil {
		return fileExecUnreadable(err)
	}

	shown, total := fileExecCapLibraries(info.needed)
	metrics := map[string]any{
		"exec_format":       info.format,
		"exec_arch":         info.arch,
		"exec_kind":         info.kind,
		"exec_needed":       shown,
		"exec_needed_total": total,
	}
	if info.bits > 0 {
		metrics["exec_bits"] = info.bits
	}
	if info.byteOrder != "" {
		metrics["exec_byte_order"] = info.byteOrder
	}
	if info.linkage != "" {
		metrics["exec_linkage"] = info.linkage
	}
	if info.interpreter != "" {
		metrics["exec_interpreter"] = fileExecClean(info.interpreter)
	}
	if len(info.arches) > 1 {
		metrics["exec_arches"] = info.arches
	}

	lines := []fileLine{
		{T("file.exec.label.format"), T("file.exec.format." + info.format)},
		{T("file.exec.label.arch"), strings.Join(info.arches, ", ")},
	}
	if info.bits > 0 {
		lines = append(lines, fileLine{T("file.exec.label.bits"), fmt.Sprintf("%d", info.bits)})
	}
	if info.byteOrder != "" {
		lines = append(lines, fileLine{T("file.exec.label.byte_order"), T("file.exec.byte_order." + info.byteOrder)})
	}
	lines = append(lines, fileLine{T("file.exec.label.kind"), T("file.exec.kind." + info.kind)})
	if info.linkage != "" {
		lines = append(lines, fileLine{T("file.exec.label.linkage"), T("file.exec.linkage." + info.linkage)})
	}
	if info.interpreter != "" {
		lines = append(lines, fileLine{T("file.exec.label.interpreter"), fileExecClean(info.interpreter)})
	}
	if total > 0 {
		value := strings.Join(shown, ", ")
		if total > len(shown) {
			value = T("file.exec.needed_more", value, len(shown), total)
		} else {
			value = T("file.exec.needed_all", value, total)
		}
		lines = append(lines, fileLine{T("file.exec.label.needed"), value})
	}

	if ctx.Err() == nil {
		if goInfo := fileExecGoInfo(file); goInfo != nil {
			metrics["exec_go"] = goInfo
			lines = append(lines, fileExecGoLines(goInfo)...)
		}
	}
	output := fileOutput{Metrics: metrics, Sections: []fileSection{{Title: T("file.exec.title"), Lines: lines}}}
	for _, note := range info.notes {
		output.Warnings = append(output.Warnings, T("file.exec.unreadable", fileExecClean(note)))
	}
	return output
}

// fileExecUnreadable은 형식 표지는 맞지만 세부를 읽지 못한 경우다. 형식 판정은 그대로 둔다.
func fileExecUnreadable(err error) fileOutput {
	return fileOutput{Warnings: []string{T("file.exec.unreadable", fileExecClean(err.Error()))}}
}

// fileExecSafely는 표준 라이브러리 parser의 panic을 오류로 바꾼다. 깨진 파일을 받는 parser라서 둔다.
func fileExecSafely(parse func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("parser panic: %v", recovered)
		}
	}()
	return parse()
}

func fileExecParseELF(r io.ReaderAt, info *fileExecInfo) error {
	reader, err := elf.NewFile(r)
	if err != nil {
		return err
	}
	defer reader.Close()
	info.format = "elf"
	info.arch = fileExecELFMachine(reader.Machine)
	info.arches = []string{info.arch}
	info.bits = map[elf.Class]int{elf.ELFCLASS32: 32, elf.ELFCLASS64: 64}[reader.Class]
	info.byteOrder = map[elf.Data]string{elf.ELFDATA2LSB: "little", elf.ELFDATA2MSB: "big"}[reader.Data]
	info.kind = map[elf.Type]string{elf.ET_EXEC: "executable", elf.ET_DYN: "pie_or_shared", elf.ET_REL: "relocatable", elf.ET_CORE: "core"}[reader.Type]
	if info.kind == "" {
		info.kind = "other"
	}
	info.linkage = "static"
	for _, prog := range reader.Progs {
		switch prog.Type {
		case elf.PT_INTERP:
			info.linkage = "dynamic"
			if prog.Filesz == 0 {
				break
			}
			if prog.Filesz > fileExecMaxInterpreter {
				info.notes = append(info.notes, "interpreter segment is too large")
				break
			}
			buffer := make([]byte, prog.Filesz)
			if n, err := io.ReadFull(prog.Open(), buffer); err != nil {
				info.notes = append(info.notes, fmt.Sprintf("interpreter segment is cut short (%d of %d bytes)", n, prog.Filesz))
			} else {
				info.interpreter = strings.TrimRight(string(buffer), "\x00")
			}
		case elf.PT_DYNAMIC:
			info.linkage = "dynamic"
		}
	}
	// ImportedLibraries는 동적 section과 문자열 표를 통째로 읽으므로, 크기를 먼저 보고 큰 파일은 읽지 않는다.
	for _, section := range reader.Sections {
		if section.Type != elf.SHT_DYNAMIC {
			continue
		}
		if section.Size > fileExecMaxDynamic || (int(section.Link) < len(reader.Sections) && reader.Sections[section.Link].Size > fileExecMaxDynamic) {
			info.notes = append(info.notes, "dynamic section is too large to read")
			return nil
		}
	}
	if libraries, err := reader.ImportedLibraries(); err != nil {
		info.notes = append(info.notes, "needed libraries: "+err.Error())
	} else {
		info.needed = libraries
	}
	return nil
}

func fileExecELFMachine(machine elf.Machine) string {
	names := map[elf.Machine]string{
		elf.EM_X86_64: "x86-64", elf.EM_386: "i386", elf.EM_AARCH64: "aarch64", elf.EM_ARM: "arm",
		elf.EM_RISCV: "riscv", elf.EM_PPC64: "ppc64", elf.EM_PPC: "ppc", elf.EM_S390: "s390",
		elf.EM_MIPS: "mips", elf.EM_LOONGARCH: "loongarch", elf.EM_SPARCV9: "sparc64",
	}
	if name, ok := names[machine]; ok {
		return name
	}
	return strings.ToLower(strings.TrimPrefix(machine.String(), "EM_"))
}

func fileExecParseMachO(r io.ReaderAt, head []byte, info *fileExecInfo) error {
	info.format = "macho"
	if len(head) >= 4 && (binary.BigEndian.Uint32(head) == 0xcafebabe || binary.BigEndian.Uint32(head) == 0xcafebabf) {
		fat, err := macho.NewFatFile(r)
		if err != nil {
			return err
		}
		defer fat.Close()
		seen := map[string]bool{}
		for _, arch := range fat.Arches {
			info.arches = append(info.arches, fileExecMachOArch(arch.Cpu, arch.SubCpu))
			if info.kind == "" {
				info.kind = fileExecMachOType(arch.Type)
			}
			libraries, err := arch.ImportedLibraries()
			if err != nil {
				continue
			}
			for _, name := range libraries {
				if !seen[name] {
					seen[name] = true
					info.needed = append(info.needed, name)
				}
			}
		}
		info.arch = strings.Join(info.arches, ", ")
		if info.kind == "" {
			info.kind = "other"
		}
		return nil
	}
	reader, err := macho.NewFile(r)
	if err != nil {
		return err
	}
	defer reader.Close()
	info.arch = fileExecMachOArch(reader.Cpu, reader.SubCpu)
	info.arches = []string{info.arch}
	info.bits = 32
	if reader.Cpu&0x01000000 != 0 {
		info.bits = 64
	}
	info.byteOrder = map[bool]string{true: "little", false: "big"}[reader.ByteOrder == binary.LittleEndian]
	info.kind = fileExecMachOType(reader.Type)
	if libraries, err := reader.ImportedLibraries(); err == nil {
		info.needed = libraries
	}
	return nil
}

// fileExecMachOArch는 slice를 가르는 CPU subtype(arm64e, x86_64h)을 이름에 붙인다. 상위 8비트는 기능 표시라 뗀다.
func fileExecMachOArch(cpu macho.Cpu, subtype uint32) string {
	name := fileExecMachOCPU(cpu)
	switch {
	case cpu == macho.CpuArm64 && subtype&0x00ffffff == 2:
		return "arm64e"
	case cpu == macho.CpuAmd64 && subtype&0x00ffffff == 8:
		return "x86_64h"
	}
	return name
}

func fileExecMachOCPU(cpu macho.Cpu) string {
	names := map[macho.Cpu]string{
		macho.Cpu386: "i386", macho.CpuAmd64: "x86-64", macho.CpuArm: "arm", macho.CpuArm64: "arm64",
		macho.CpuPpc: "ppc", macho.CpuPpc64: "ppc64",
	}
	if name, ok := names[cpu]; ok {
		return name
	}
	return strings.ToLower(strings.TrimPrefix(cpu.String(), "Cpu"))
}

func fileExecMachOType(kind macho.Type) string {
	switch kind {
	case macho.TypeObj:
		return "relocatable"
	case macho.TypeExec:
		return "executable"
	case macho.TypeDylib:
		return "shared_library"
	case macho.TypeBundle:
		return "bundle"
	}
	return "other"
}

// fileExecGoInfo는 Go로 빌드한 파일의 build 정보다. Go 파일이 아니거나 읽지 못하면 nil이고 경고도 아니다.
func fileExecGoInfo(r io.ReaderAt) map[string]any {
	var info *buildinfo.BuildInfo
	if err := fileExecSafely(func() (err error) { info, err = buildinfo.Read(r); return err }); err != nil || info == nil {
		return nil
	}
	result := map[string]any{"version": fileExecClean(info.GoVersion)}
	if info.Main.Path != "" {
		result["module"] = fileExecClean(info.Main.Path)
	}
	if info.Main.Version != "" {
		result["module_version"] = fileExecClean(info.Main.Version)
	}
	settings := map[string]string{
		"vcs.revision": "vcs_revision", "vcs.time": "vcs_time", "vcs.modified": "vcs_modified",
		"GOOS": "GOOS", "GOARCH": "GOARCH", "CGO_ENABLED": "CGO_ENABLED",
	}
	for _, setting := range info.Settings {
		if key, ok := settings[setting.Key]; ok {
			result[key] = fileExecClean(setting.Value)
		}
	}
	return result
}

func fileExecGoLines(goInfo map[string]any) []fileLine {
	text := func(key string) string { value, _ := goInfo[key].(string); return value }
	lines := []fileLine{{T("file.exec.label.go"), text("version")}}
	if module := text("module"); module != "" {
		lines = append(lines, fileLine{T("file.exec.label.go_module"), strings.TrimSpace(module + " " + text("module_version"))})
	}
	if revision := text("vcs_revision"); revision != "" {
		value := revision
		if when := text("vcs_time"); when != "" {
			value += " (" + when + ")"
		}
		if text("vcs_modified") == "true" {
			value += " " + T("file.exec.modified")
		}
		lines = append(lines, fileLine{T("file.exec.label.go_vcs"), value})
	}
	if goos := text("GOOS"); goos != "" {
		target := goos + "/" + text("GOARCH")
		if cgo := text("CGO_ENABLED"); cgo != "" {
			target += ", CGO_ENABLED=" + cgo
		}
		lines = append(lines, fileLine{T("file.exec.label.go_target"), target})
	}
	return lines
}
