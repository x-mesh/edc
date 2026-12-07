package edc

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func fileTestGzip(t *testing.T, content []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	writer.Write(content)
	writer.Close()
	return buffer.Bytes()
}

func fileTestZip(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, _ := writer.Create("a.txt")
	entry.Write([]byte("a"))
	writer.Close()
	return buffer.Bytes()
}

func fileTestTar(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	writer.WriteHeader(&tar.Header{Name: "a.txt", Mode: 0o644, Size: 1, Format: tar.FormatUSTAR})
	writer.Write([]byte("a"))
	writer.Close()
	return buffer.Bytes()
}

func fileTestCertificate(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "edc test"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func fileTestPrivateKey(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func TestFileTypeDetectsEachTypeFromContent(t *testing.T) {
	bmp := make([]byte, 54)
	copy(bmp, "BM")
	binary.LittleEndian.PutUint32(bmp[14:], 40)
	fat := []byte{0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 2}
	javaClass := []byte{0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 0x34}
	for _, row := range []struct {
		name, want, detail string
		content            []byte
		magic              fileMagic
	}{
		{"elf", "elf", "64-bit LSB", append([]byte("\x7fELF\x02\x01\x01"), make([]byte, 57)...), fileMagic{0, 4}},
		{"macho thin", "macho", "64-bit", append([]byte{0xcf, 0xfa, 0xed, 0xfe}, make([]byte, 28)...), fileMagic{0, 4}},
		{"macho fat", "macho", "fat, 2 architectures", append(fat, make([]byte, 40)...), fileMagic{0, 4}},
		{"macho fat swapped", "macho", "fat, 2 architectures", append([]byte{0xbe, 0xba, 0xfe, 0xca, 2, 0, 0, 0}, make([]byte, 40)...), fileMagic{0, 4}},
		{"macho fat 64 swapped", "macho", "fat, 3 architectures", append([]byte{0xbf, 0xba, 0xfe, 0xca, 3, 0, 0, 0}, make([]byte, 40)...), fileMagic{0, 4}},
		{"java class is not macho", "data", "", append(javaClass, make([]byte, 40)...), fileMagic{}},
		{"gzip", "gzip", "", fileTestGzip(t, []byte("hello")), fileMagic{0, 2}},
		{"zstd", "zstd", "", []byte{0x28, 0xb5, 0x2f, 0xfd, 0x24, 0x00, 0x01, 0x00}, fileMagic{0, 4}},
		{"xz", "xz", "", []byte{0xfd, '7', 'z', 'X', 'Z', 0x00, 0x00, 0x04}, fileMagic{0, 6}},
		{"bzip2", "bzip2", "", []byte("BZh91AY&SY\x00\x00"), fileMagic{0, 4}},
		{"zip", "zip", "", fileTestZip(t), fileMagic{0, 4}},
		{"tar", "tar", "", fileTestTar(t), fileMagic{257, 5}},
		{"7z", "7z", "", []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c, 0, 4}, fileMagic{0, 6}},
		{"rar", "rar", "", []byte("Rar!\x1a\x07\x01\x00"), fileMagic{0, 6}},
		{"lz4", "lz4", "", []byte{0x04, 0x22, 0x4d, 0x18, 0x64, 0x40, 0xa7}, fileMagic{0, 4}},
		{"pem", "pem", "CERTIFICATE", []byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"), fileMagic{0, 27}},
		{"der certificate", "der_certificate", "", fileTestCertificate(t), fileMagic{0, 2}},
		{"sqlite", "sqlite", "", append([]byte("SQLite format 3\x00"), make([]byte, 84)...), fileMagic{0, 16}},
		{"png", "png", "", append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 16)...), fileMagic{0, 8}},
		{"jpeg", "jpeg", "", []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F', 0}, fileMagic{0, 3}},
		{"gif", "gif", "", []byte("GIF89a\x01\x00\x01\x00\x00"), fileMagic{0, 6}},
		{"webp", "webp", "", []byte("RIFF\x24\x00\x00\x00WEBPVP8 "), fileMagic{0, 12}},
		{"bmp", "bmp", "", bmp, fileMagic{0, 2}},
		{"tiff", "tiff", "", []byte("II*\x00\x08\x00\x00\x00"), fileMagic{0, 4}},
		{"pdf", "pdf", "", []byte("%PDF-1.7\n%\xe2\xe3\n"), fileMagic{0, 5}},
		{"script through env", "script", "python3", []byte("#!/usr/bin/env python3\nprint(1)\n"), fileMagic{0, 2}},
		{"script", "script", "/bin/sh", []byte("#!/bin/sh -e\necho hi\n"), fileMagic{0, 2}},
		{"text", "text", "", []byte("hello\nworld\n"), fileMagic{}},
		{"empty", "empty", "", []byte{}, fileMagic{}},
		{"data", "data", "", []byte{0, 1, 2, 3, 4}, fileMagic{}},
	} {
		kind, detail, magic := fileDetectType(row.content)
		if kind != row.want || detail != row.detail || magic != row.magic {
			t.Errorf("%s: got %q %q %+v, want %q %q %+v", row.name, kind, detail, magic, row.want, row.detail, row.magic)
		}
	}
}

func TestFileTypeShortAndEmptyFiles(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	for _, row := range []struct {
		name, want string
		content    []byte
	}{
		{"empty", "empty", nil},
		{"short", "text", []byte("\x89PN")},
		{"gzipish", "gzip", []byte{0x1f, 0x8b, 0x08}},
	} {
		path := fileTestWrite(t, dir, row.name, row.content)
		_, report := fileTestJSON(t, nil, path)
		if result := fileTestOne(t, report); result.Metrics["type"] != row.want {
			t.Errorf("%s: %+v", row.name, result.Metrics)
		}
	}
}

func TestFileTypeExtensionMismatchWarns(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	elf := append([]byte("\x7fELF\x02\x01\x01"), make([]byte, 57)...)
	for _, row := range []struct {
		name     string
		content  []byte
		mismatch bool
	}{
		{"image.png", fileTestGzip(t, []byte("x")), true},
		{"notes.txt", elf, true},
		{"program", elf, false},
		{"program.xyz", elf, false},
		{"archive.tgz", fileTestGzip(t, []byte("x")), false},
		{"empty.json", nil, false},
	} {
		path := fileTestWrite(t, dir, row.name, row.content)
		_, report := fileTestJSON(t, nil, path)
		result := fileTestOne(t, report)
		if result.Metrics["extension_mismatch"] != row.mismatch {
			t.Errorf("%s: metrics %+v", row.name, result.Metrics)
		}
		warned := result.Status == StatusWarn
		if warned != row.mismatch {
			t.Errorf("%s: status %s warnings %q", row.name, result.Status, result.Warnings)
		}
		if row.mismatch {
			text := strings.Join(result.Warnings, " ")
			if !strings.Contains(text, filepath.Ext(row.name)) || !strings.Contains(text, result.Metrics["type"].(string)) {
				t.Errorf("%s: the warning must name both: %q", row.name, text)
			}
		}
	}
}

func TestFileTypeHeadIsBoundedAndDumped(t *testing.T) {
	content := bytes.Repeat([]byte{0x1f, 0x8b, 'a', 'b'}, 2500)
	path := fileTestWrite(t, t.TempDir(), "big.gz", content)
	var headSize int
	fileTestInspectors(t, fileInspector{Name: "probe", Order: 100, Applies: fileTestAlways, Inspect: func(_ context.Context, f *fileFacts) fileOutput {
		headSize = len(f.Head)
		return fileOutput{}
	}})
	_, report := fileTestJSON(t, nil, path)
	result := fileTestOne(t, report)
	if headSize != fileHeadBytes {
		t.Fatalf("head %d bytes, want %d", headSize, fileHeadBytes)
	}
	if got := result.Metrics["head_hex"]; got != hex.EncodeToString(content[:64]) {
		t.Fatalf("head_hex %v", got)
	}
	if magic, _ := result.Metrics["magic"].(map[string]interface{}); magic["offset"] != float64(0) || magic["length"] != float64(2) {
		t.Fatalf("magic %#v", result.Metrics["magic"])
	}
	_, verbose := fileTestJSON(t, nil, "-v", path)
	if got, _ := fileTestOne(t, verbose).Metrics["head_hex"].(string); len(got) != 512 {
		t.Fatalf("-v head_hex has %d hex digits", len(got))
	}
	_, output := fileTestTerminal(t, nil, path)
	for _, want := range []string{"00000000  1f 8b 61 62 1f 8b 61 62  1f 8b 61 62 1f 8b 61 62  |..ab..ab..ab..ab|", "00000030", "gzip"} {
		if !strings.Contains(output, want) {
			t.Errorf("terminal misses %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "00000040") {
		t.Errorf("the default dump is 64 bytes:\n%s", output)
	}
}

func TestFileTypeDumpPaintsTheMagicRange(t *testing.T) {
	head := []byte("\x1f\x8babcdefghijklmnopq")
	plain := strings.Join(formatFileDump(head, fileMagic{0, 2}, textStyle{}), "\n")
	colored := strings.Join(formatFileDump(head, fileMagic{0, 2}, textStyle{color: true}), "\n")
	if colored == plain || ansi.Strip(colored) != plain {
		t.Fatalf("plain %q colored %q", plain, colored)
	}
	if !strings.Contains(colored, textStyle{color: true}.paint("1f", richCyan)) || strings.Contains(colored, textStyle{color: true}.paint("61", richCyan)) {
		t.Fatalf("only the magic bytes are painted: %q", colored)
	}
}

func TestFileTypeDERPrivateKeyBytesNeverLeave(t *testing.T) {
	fileTestInspectors(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8 := func(key any) []byte {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	sec1, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	// 암호화된 PKCS#8과 PKCS#12는 앞부분만 맞춘다. 뒤는 키 본문 대신 임의 바이트다.
	filler := make([]byte, 96)
	if _, err := rand.Read(filler); err != nil {
		t.Fatal(err)
	}
	encrypted := append([]byte{0x30, 0x81, 0xa0, 0x30, 0x4e, 0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x05, 0x0d}, filler...)
	pkcs12 := append([]byte{0x30, 0x82, 0x09, 0x00, 0x02, 0x01, 0x03, 0x30, 0x82}, filler...)
	// 4GiB를 넘는 길이는 5바이트 이상의 긴 길이 형식으로 적는다.
	huge := append([]byte{0x30, 0x85, 0x01, 0x00, 0x00, 0x00, 0x00, 0x02, 0x01, 0x00, 0x02, 0x82}, filler...)
	hugeEncrypted := append([]byte{0x30, 0x88, 0, 0, 0, 0x01, 0, 0, 0, 0, 0x30, 0x4e, 0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x05, 0x0d}, filler...)
	keys := map[string][]byte{
		"rsa-pkcs1.der": x509.MarshalPKCS1PrivateKey(rsaKey), "rsa-pkcs8.der": pkcs8(rsaKey), "ec-sec1.der": sec1,
		"ec-pkcs8.der": pkcs8(ecKey), "ed25519.der": pkcs8(edKey), "encrypted.der": encrypted, "bundle.p12": pkcs12,
		"huge.der": huge, "huge-encrypted.der": hugeEncrypted,
	}
	dir := t.TempDir()
	for name, der := range keys {
		path := fileTestWrite(t, dir, name, der)
		secret := hex.EncodeToString(der[len(der)-24 : len(der)-8])
		for _, args := range [][]string{{path}, {"-v", path}} {
			_, output := fileTestTerminal(t, nil, args...)
			_, report := fileTestJSON(t, nil, args...)
			result := fileTestOne(t, report)
			encoded, _ := json.Marshal(report)
			if result.Metrics["head_hex"] != "" || result.Metrics["head_hidden"] != true || !strings.Contains(output, "hidden") {
				t.Fatalf("%s %v: head_hex %q hidden %v\n%s", name, args, result.Metrics["head_hex"], result.Metrics["head_hidden"], output)
			}
			dump := strings.ReplaceAll(strings.ToLower(output), " ", "")
			if strings.Contains(dump, secret[:16]) || strings.Contains(string(encoded), secret) {
				t.Fatalf("%s %v leaks key bytes", name, args)
			}
		}
	}
	certPath := fileTestWrite(t, dir, "cert.der", fileTestCertificate(t))
	publicDER, err := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	publicPath := fileTestWrite(t, dir, "public.der", publicDER)
	textPath := fileTestWrite(t, dir, "zero.txt", []byte("0\x02\x01\x00 is not a key"))
	for _, path := range []string{certPath, publicPath, textPath} {
		_, report := fileTestJSON(t, nil, path)
		result := fileTestOne(t, report)
		if head, _ := result.Metrics["head_hex"].(string); head == "" || result.Metrics["head_hidden"] == true {
			t.Errorf("%s must keep its dump: %+v", filepath.Base(path), result.Metrics)
		}
	}
}

func TestFileTypePrivateKeyBytesNeverLeave(t *testing.T) {
	fileTestInspectors(t)
	key := fileTestPrivateKey(t)
	path := fileTestWrite(t, t.TempDir(), "server.key", key)
	block, _ := pem.Decode(key)
	body := strings.Split(string(key), "\n")[1]
	secrets := []string{body[:16], hex.EncodeToString([]byte(body[:8])), hex.EncodeToString(block.Bytes[:8])}
	for _, args := range [][]string{{path}, {"-v", path}} {
		_, output := fileTestTerminal(t, nil, args...)
		_, report := fileTestJSON(t, nil, args...)
		result := fileTestOne(t, report)
		encoded, _ := json.Marshal(report)
		head, _ := result.Metrics["head_hex"].(string)
		shown, _ := hex.DecodeString(head)
		if string(shown) != "-----BEGIN PRIVATE KEY-----" || result.Metrics["type"] != "pem" {
			t.Fatalf("head_hex shows %q, metrics %+v", shown, result.Metrics)
		}
		if !strings.Contains(output, "hidden") {
			t.Errorf("the dump must say the rest is hidden:\n%s", output)
		}
		dump := strings.ToLower(output)
		for _, secret := range secrets {
			if strings.Contains(output, secret) || strings.Contains(dump, secret) || strings.Contains(string(encoded), secret) {
				t.Fatalf("%v leaks %q:\n%s", args, secret, output)
			}
		}
	}
}

func TestFileTypeRedactOmitsTheDump(t *testing.T) {
	fileTestInspectors(t)
	path := fileTestWrite(t, t.TempDir(), ".env", []byte("TOKEN=secret-value\n"))
	_, report := fileTestJSON(t, nil, "--redact", path)
	if _, ok := fileTestOne(t, report).Metrics["head_hex"]; ok {
		t.Fatal("--redact must drop head_hex")
	}
	_, output := fileTestTerminal(t, nil, "--redact", path)
	if strings.Contains(output, "00000000") || strings.Contains(output, "secret") {
		t.Fatalf("--redact must drop the dump:\n%s", output)
	}
}

func TestFileTypeFIFOSwappedAfterLstatIsNotRead(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	regular := fileTestWrite(t, dir, "regular", []byte("hello"))
	fifo := filepath.Join(dir, "swapped")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	src := defaultFileSources()
	src.Lstat = func(name string) (os.FileInfo, error) {
		if name == fifo {
			return os.Lstat(regular)
		}
		return os.Lstat(name)
	}
	src.Stat = func(name string) (os.FileInfo, error) {
		if real, _ := filepath.EvalSymlinks(fifo); name == real {
			return os.Stat(regular)
		}
		return os.Stat(name)
	}
	done := make(chan Report, 1)
	go func() {
		_, report := fileTestJSON(t, src, fifo)
		done <- report
	}()
	select {
	case report := <-done:
		result := fileTestOne(t, report)
		if _, read := result.Metrics["type"]; read || result.Metrics["kind"] != "regular" || result.Status != StatusWarn {
			t.Fatalf("result %+v", result)
		}
		if !strings.Contains(strings.Join(result.Warnings, " "), "changed") {
			t.Fatalf("warnings %q", result.Warnings)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("edc file blocked on the swapped FIFO")
	}
}

func TestFileTypePEMNeedsTheMarkerAtALineStart(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	key := strings.ReplaceAll(string(fileTestPrivateKey(t)), "\n", "\\n")
	jsonPath := fileTestWrite(t, dir, "service.json", []byte(`{"type": "service_account", "private_key": "`+key+`"}`))
	yamlPath := fileTestWrite(t, dir, "values.yaml", []byte("tls:\n  cert: |\n    -----BEGIN CERTIFICATE-----\n    MIIB\n    -----END CERTIFICATE-----\n"))
	bundle := fileTestWrite(t, dir, "cert.pem", []byte("# bundle\n# from the vendor\n-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"))
	for path, want := range map[string]string{jsonPath: "text", yamlPath: "text", bundle: "pem"} {
		_, report := fileTestJSON(t, nil, path)
		result := fileTestOne(t, report)
		if result.Metrics["type"] != want || result.Status != StatusPass {
			t.Errorf("%s: %+v", filepath.Base(path), result)
		}
	}
	_, report := fileTestJSON(t, nil, "-v", jsonPath)
	result := fileTestOne(t, report)
	head, _ := hex.DecodeString(result.Metrics["head_hex"].(string))
	if result.Metrics["head_hidden"] != true || !strings.HasSuffix(string(head), "PRIVATE KEY-----") {
		t.Fatalf("a key inside JSON is still cut: %q %+v", head, result.Metrics)
	}
}
