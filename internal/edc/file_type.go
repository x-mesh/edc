package edc

import (
	"bytes"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	// fileHeadBytes는 형식을 고르려고 읽는 앞부분의 길이다. 파일 크기와 상관없이 이만큼만 읽는다. st_size가 0인 /proc 파일도 같다.
	fileHeadBytes = 4096
	// fileHexBytes는 head_hex와 화면 dump에 보이는 바이트 수다. -v이면 fileHexVerboseBytes다.
	fileHexBytes        = 64
	fileHexVerboseBytes = 256
	// fileDumpRow는 dump 한 줄의 바이트 수다.
	fileDumpRow = 16
)

// fileKeyMarker가 앞부분에 있으면 개인 키다. dump는 BEGIN 줄 끝에서 멈춘다.
var fileKeyMarker = []byte("PRIVATE KEY-----")

// fileMagic은 형식을 알려 준 바이트의 위치다.
type fileMagic struct {
	Offset int `json:"offset"`
	Length int `json:"length"`
}

// fileHeadView는 화면에 그릴 앞부분이다. hidden이면 개인 키라 뒤를 잘랐다.
type fileHeadView struct {
	bytes  []byte
	magic  fileMagic
	hidden bool
}

// filePackMagic은 packFormat과 packForeignFormat이 고른 형식의 표시 길이다.
var filePackMagic = map[string]int{"gzip": 2, "zstd": 4, packFormatBzip2: 4, packFormatXZ: 6, packFormatZip: 4, "7z": 6, "rar": 6, "lz4": 4}

// fileSignature는 정해진 위치의 바이트로 고르는 형식이다.
type fileSignature struct {
	kind   string
	offset int
	magic  string
}

var fileSignatures = []fileSignature{
	{"sqlite", 0, "SQLite format 3\x00"},
	{"png", 0, "\x89PNG\r\n\x1a\n"},
	{"jpeg", 0, "\xff\xd8\xff"},
	{"gif", 0, "GIF87a"},
	{"gif", 0, "GIF89a"},
	{"pdf", 0, "%PDF-"},
	{"tiff", 0, "II*\x00"},
	{"tiff", 0, "MM\x00*"},
	{"tar", 257, "ustar"},
}

// fileExtensionTypes는 확장자마다 내용으로 허용하는 형식이다. 표에 없는 확장자와 확장자가 없는 이름은 경고하지 않는다.
var fileExtensionTypes = map[string][]string{
	".gz": {"gzip"}, ".tgz": {"gzip"}, ".zst": {"zstd"}, ".zstd": {"zstd"}, ".xz": {"xz"}, ".txz": {"xz"},
	".bz2": {"bzip2"}, ".tbz2": {"bzip2"}, ".7z": {"7z"}, ".rar": {"rar"}, ".lz4": {"lz4"}, ".tar": {"tar"},
	".zip": {"zip"}, ".jar": {"zip"}, ".war": {"zip"}, ".docx": {"zip"}, ".xlsx": {"zip"}, ".pptx": {"zip"}, ".apk": {"zip"}, ".epub": {"zip"},
	".png": {"png"}, ".jpg": {"jpeg"}, ".jpeg": {"jpeg"}, ".gif": {"gif"}, ".webp": {"webp"}, ".bmp": {"bmp"}, ".tif": {"tiff"}, ".tiff": {"tiff"},
	".pdf": {"pdf"}, ".pem": {"pem", "der_certificate"}, ".crt": {"pem", "der_certificate"}, ".cer": {"pem", "der_certificate"}, ".der": {"der_certificate"},
	".db": {"sqlite"}, ".sqlite": {"sqlite"}, ".sqlite3": {"sqlite"},
	".json": {"text"}, ".yaml": {"text"}, ".yml": {"text"}, ".toml": {"text"}, ".txt": {"text"}, ".md": {"text"}, ".csv": {"text"},
	".sh": {"script", "text"}, ".py": {"script", "text"},
}

// fileExamineHead는 일반 파일(또는 일반 파일을 가리키는 link)의 앞부분을 읽고 형식을 고른다. 다른 종류는 열지 않는다.
func fileExamineHead(f *fileFacts, result *Result, entry *fileEntry) {
	regular := f.Kind == "regular" || f.Kind == "symlink" && f.Target != nil && f.Target.Mode().IsRegular()
	if !regular {
		return
	}
	head, err := fileReadHead(f)
	if err != nil {
		switch {
		case errors.Is(err, errFileChanged), errors.Is(err, errFileNoData):
			result.Warnings = append(result.Warnings, err.Error())
		default:
			result.Warnings = append(result.Warnings, T("file.warning.head_unreadable", err))
		}
		return
	}
	f.Head = head
	f.Type, f.TypeDetail, entry.magic = fileDetectType(head)
	result.Metrics["type"], result.Metrics["type_detail"] = f.Type, f.TypeDetail
	if entry.magic.Length > 0 {
		result.Metrics["magic"] = entry.magic
	}
	extension := strings.ToLower(filepath.Ext(f.Path))
	mismatch := fileExtensionMismatch(extension, f.Type)
	result.Metrics["extension_mismatch"] = mismatch
	if mismatch {
		result.Warnings = append(result.Warnings, T("file.warning.extension", extension, f.Type))
	}
	// --redact는 공유할 보고서다. .env처럼 앞부분이 비밀인 파일이 있어 형식과 상관없이 dump를 뺀다.
	if f.Redact {
		return
	}
	limit := fileHexBytes
	if f.Verbose {
		limit = fileHexVerboseBytes
	}
	shown, hidden := fileHeadShown(head, limit)
	result.Metrics["head_hex"] = hex.EncodeToString(shown)
	if hidden {
		result.Metrics["head_hidden"] = true
	}
	entry.head = &fileHeadView{bytes: shown, magic: entry.magic, hidden: hidden}
}

// fileReadHead는 앞의 fileHeadBytes 바이트까지만 읽는다. 크기를 보지 않고 읽으므로 st_size가 0인 파일도 내용을 읽는다.
func fileReadHead(f *fileFacts) ([]byte, error) {
	file, err := fileOpenRegular(f)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	buffer := make([]byte, fileHeadBytes)
	n, err := io.ReadFull(file, buffer)
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		err = nil
	case errors.Is(err, syscall.EAGAIN):
		return nil, errFileNoData
	}
	return buffer[:n], err
}

// fileHeadShown은 dump에 보일 바이트다. PEM 개인 키는 BEGIN 줄 끝에서 자르고, DER 개인 키는 하나도 보이지 않는다.
// 키 본문은 화면에도 JSON에도 내지 않는다.
func fileHeadShown(head []byte, limit int) ([]byte, bool) {
	shown := head[:min(len(head), limit)]
	if fileLooksDERPrivateKey(head) {
		return shown[:0], true
	}
	index := bytes.Index(head, fileKeyMarker)
	if index < 0 {
		return shown, false
	}
	return shown[:min(len(shown), index+len(fileKeyMarker))], true
}

func fileExtensionMismatch(extension, kind string) bool {
	allowed, known := fileExtensionTypes[extension]
	return known && kind != "empty" && !slices.Contains(allowed, kind)
}

// fileDetectType은 내용으로 형식을 고른다. 확장자는 보지 않는다. 어느 비교도 길이를 먼저 확인하므로 짧은 앞부분에서도 안전하다.
func fileDetectType(head []byte) (kind, detail string, magic fileMagic) {
	if len(head) == 0 {
		return "empty", "", fileMagic{}
	}
	if bytes.HasPrefix(head, []byte("\x7fELF")) {
		return "elf", fileELFDetail(head), fileMagic{0, 4}
	}
	if detail, ok := fileMachODetail(head); ok {
		return "macho", detail, fileMagic{0, 4}
	}
	if format := packFormat(head); format != "" {
		return format, "", fileMagic{0, filePackMagic[format]}
	}
	if format := packForeignFormat(head); format != "" {
		return format, "", fileMagic{0, filePackMagic[format]}
	}
	for _, signature := range fileSignatures {
		end := signature.offset + len(signature.magic)
		if len(head) >= end && string(head[signature.offset:end]) == signature.magic {
			return signature.kind, "", fileMagic{signature.offset, len(signature.magic)}
		}
	}
	if len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP" {
		return "webp", "", fileMagic{0, 12}
	}
	if fileLooksBMP(head) {
		return "bmp", "", fileMagic{0, 2}
	}
	if fileLooksDERCertificate(head) {
		return "der_certificate", "", fileMagic{0, 2}
	}
	// cat과 grep처럼 NUL이 있으면 text로 보지 않는다.
	if bytes.IndexByte(head, 0) >= 0 {
		return "data", "", fileMagic{}
	}
	if bytes.HasPrefix(head, []byte("#!")) {
		return "script", fileScriptInterpreter(head), fileMagic{0, 2}
	}
	if index := filePEMBegin(head); index >= 0 {
		rest := head[index+len("-----BEGIN "):]
		if end := bytes.Index(rest, []byte("-----")); end > 0 && bytes.IndexByte(rest[:end], '\n') < 0 {
			return "pem", string(rest[:end]), fileMagic{index, len("-----BEGIN ") + end + len("-----")}
		}
	}
	return "text", "", fileMagic{}
}

// filePEMBegin은 줄 맨 앞에 있는 첫 BEGIN 표시의 위치다. JSON 문자열이나 YAML 블록 안에 든 PEM은 그 설정 파일의 값이라
// pem으로 보지 않는다. 인증서 묶음 앞의 주석 줄은 건너뛴다.
func filePEMBegin(head []byte) int {
	marker := []byte("-----BEGIN ")
	for offset := 0; offset < len(head); {
		index := bytes.Index(head[offset:], marker)
		if index < 0 {
			return -1
		}
		index += offset
		if index == 0 || head[index-1] == '\n' {
			return index
		}
		offset = index + len(marker)
	}
	return -1
}

func fileELFDetail(head []byte) string {
	if len(head) < 6 {
		return ""
	}
	class := map[byte]string{1: "32-bit", 2: "64-bit"}[head[4]]
	order := map[byte]string{1: "LSB", 2: "MSB"}[head[5]]
	return strings.TrimSpace(class + " " + order)
}

// fileMachODetail은 thin과 fat Mach-O를 고른다. fat의 표시 CAFEBABE는 Java class 파일과 같아서, 뒤의 개수가 Java class의
// major version(45 이상)보다 작을 때만 fat으로 본다.
func fileMachODetail(head []byte) (string, bool) {
	if len(head) < 4 {
		return "", false
	}
	switch binary.BigEndian.Uint32(head) {
	case 0xfeedface, 0xcefaedfe:
		return "32-bit", true
	case 0xfeedfacf, 0xcffaedfe:
		return "64-bit", true
	case 0xcafebabe, 0xcafebabf, 0xbebafeca, 0xbfbafeca:
		if len(head) < 8 {
			return "", false
		}
		// 바이트 순서가 뒤집힌 fat 헤더(FAT_CIGAM, FAT_CIGAM_64)는 개수도 little endian이다.
		count := binary.BigEndian.Uint32(head[4:])
		if head[0] == 0xbe || head[0] == 0xbf {
			count = binary.LittleEndian.Uint32(head[4:])
		}
		if count > 0 && count < 45 {
			return fmt.Sprintf("fat, %d architectures", count), true
		}
	}
	return "", false
}

// fileLooksBMP는 "BM" 뒤의 DIB header 크기까지 본다. "BM"으로 시작하는 text가 많아서다.
func fileLooksBMP(head []byte) bool {
	if len(head) < 18 || string(head[:2]) != "BM" {
		return false
	}
	switch binary.LittleEndian.Uint32(head[14:]) {
	case 12, 40, 52, 56, 108, 124:
		return true
	}
	return false
}

// fileLooksDERCertificate는 SEQUENCE 안에 SEQUENCE(tbsCertificate)로 시작하는 DER이다. 인증서 전체가 앞부분에 들어오면
// 실제로 parse해서 확인한다. 같은 모양의 다른 DER(CSR 등)을 인증서로 부르지 않으려는 것이다.
func fileLooksDERCertificate(head []byte) bool {
	outer, length, ok := fileDERSequence(head)
	if !ok {
		return false
	}
	if _, _, ok := fileDERSequence(head[outer:]); !ok {
		return false
	}
	total := outer + length
	if total > len(head) {
		return true
	}
	_, err := x509.ParseCertificate(head[:total])
	return err == nil
}

// fileDERSequence는 data가 1바이트나 2바이트 긴 길이 형식의 SEQUENCE로 시작하는지 본다. header 길이와 내용 길이를 돌려준다.
// 인증서는 128바이트보다 길어서 짧은 길이 형식은 보지 않는다.
func fileDERSequence(data []byte) (header, length int, ok bool) {
	if len(data) < 4 || data[0] != 0x30 {
		return 0, 0, false
	}
	switch data[1] {
	case 0x81:
		return 3, int(data[2]), true
	case 0x82:
		return 4, int(binary.BigEndian.Uint16(data[2:])), true
	}
	return 0, 0, false
}

// fileDERKeyVersions는 개인 키를 담는 DER 구조가 SEQUENCE 바로 다음에 두는 version INTEGER다.
// PKCS#1 RSA와 PKCS#8은 0, SEC1 EC는 1, PKCS#12는 3이다.
var fileDERKeyVersions = [][]byte{{0x02, 0x01, 0x00}, {0x02, 0x01, 0x01}, {0x02, 0x01, 0x03}}

// fileDEREncryptedKeyOIDs는 암호화된 PKCS#8의 알고리즘 OID 앞부분이다: PKCS#5(1.2.840.113549.1.5)와 PKCS#12 PBE(1.2.840.113549.1.12.1).
var fileDEREncryptedKeyOIDs = [][]byte{{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x05}, {0x06, 0x0a, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x0c, 0x01}}

// fileLooksDERPrivateKey는 앞부분이 DER로 쓴 개인 키 구조로 보이는지다. 인증서와 공개 키는 첫 원소가 version INTEGER나
// 암호 알고리즘 SEQUENCE가 아니라서 걸리지 않는다. 잘못 걸리면 dump를 숨길 뿐이므로 넓게 잡는다.
func fileLooksDERPrivateKey(head []byte) bool {
	header, ok := fileDERHeader(head)
	if !ok {
		return false
	}
	body := head[header:]
	for _, version := range fileDERKeyVersions {
		if bytes.HasPrefix(body, version) {
			return true
		}
	}
	inner, ok := fileDERHeader(body)
	if !ok {
		return false
	}
	for _, oid := range fileDEREncryptedKeyOIDs {
		if bytes.HasPrefix(body[inner:], oid) {
			return true
		}
	}
	return false
}

// fileDERHeader는 data가 SEQUENCE로 시작하면 그 header 길이다. 짧은 길이 형식과 1-8바이트 긴 길이 형식을 받는다.
// 길이 값은 읽지 않고 header를 건너뛰는 데만 쓰므로, 4GiB를 넘는 길이(5바이트 이상)도 받아야 키 판별이 빠지지 않는다.
func fileDERHeader(data []byte) (int, bool) {
	if len(data) < 2 || data[0] != 0x30 {
		return 0, false
	}
	switch first := data[1]; {
	case first < 0x80:
		return 2, true
	case first >= 0x81 && first <= 0x88:
		return 2 + int(first&0x7f), len(data) >= 2+int(first&0x7f)
	}
	return 0, false
}

// fileScriptInterpreter는 shebang의 해석기다. /usr/bin/env는 그 뒤의 첫 명령 이름을 쓴다.
func fileScriptInterpreter(head []byte) string {
	line, _, _ := bytes.Cut(head[2:], []byte("\n"))
	fields := strings.Fields(string(line))
	if len(fields) == 0 {
		return ""
	}
	if filepath.Base(fields[0]) != "env" {
		return fields[0]
	}
	for _, field := range fields[1:] {
		if !strings.HasPrefix(field, "-") && !strings.Contains(field, "=") {
			return field
		}
	}
	return ""
}

// formatFileDump는 offset, 16진수, ASCII를 한 줄에 16바이트씩 쓴다. 찍을 수 없는 바이트는 "."이고, 색을 쓰면 형식을 알려 준
// 바이트를 칠한다.
func formatFileDump(head []byte, magic fileMagic, style textStyle) []string {
	inMagic := func(index int) bool { return index >= magic.Offset && index < magic.Offset+magic.Length }
	var lines []string
	for start := 0; start < len(head); start += fileDumpRow {
		row := head[start:min(len(head), start+fileDumpRow)]
		var hexPart, asciiPart strings.Builder
		for column := range fileDumpRow {
			if column == fileDumpRow/2 {
				hexPart.WriteString(" ")
			}
			if column >= len(row) {
				hexPart.WriteString("   ")
				continue
			}
			value := row[column]
			text, char := fmt.Sprintf("%02x", value), "."
			if value >= 0x20 && value < 0x7f {
				char = string(rune(value))
			}
			if inMagic(start + column) {
				text, char = style.paint(text, richCyan), style.paint(char, richCyan)
			}
			hexPart.WriteString(text + " ")
			asciiPart.WriteString(char)
		}
		lines = append(lines, fmt.Sprintf("%08x  %s |%s|", start, hexPart.String(), asciiPart.String()))
	}
	return lines
}
