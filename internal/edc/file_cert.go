package edc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// 한 파일에서 자세히 보여 주는 인증서와 키의 수, 인증서 하나에서 보여 주는 SAN의 수다.
const (
	fileCertShownMax = 10
	fileCertSANMax   = 20
)

// 개인 키는 파싱 오류에 키 조각이 들 수 있어 오류 문자열을 어디에도 쓰지 않는다. 호출한 쪽은 이 값 하나로만 안다.
var errFileCertKeyUnreadable = errors.New("key not readable")

var errFileCertTooLarge = errors.New("too large to be a certificate file")

// 인증서나 키가 든 파일(PEM, DER, 한 줄 OpenSSH 공개 키)만 읽는다.
var fileCertInspector = fileInspector{Name: "cert", Order: 310, Applies: fileCertApplies, Inspect: fileCertInspect}

func init() { registerFileInspector(fileCertInspector) }

func fileCertApplies(f *fileFacts) bool {
	switch f.Type {
	case "pem", "der_certificate":
		return true
	case "text":
		return fileCertLooksLikeSSHPublicKey(f.Head)
	}
	return false
}

// fileCertSSHKeyLine은 authorized_keys 줄처럼 옵션이 앞에 붙어도 키 형식과 base64 본문이 이어지는 줄을 찾는다.
var fileCertSSHKeyLine = regexp.MustCompile(`(?:^|[\s,])(?:ssh-|ecdsa-sha2-|sk-ssh-|sk-ecdsa-)[A-Za-z0-9@.-]*\s+[A-Za-z0-9+/]{16,}`)

// fileCertLooksLikeSSHPublicKey는 머리의 주석과 빈 줄 뒤 첫 줄만 본다.
func fileCertLooksLikeSSHPublicKey(head []byte) bool {
	for _, line := range bytes.Split(head, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		return fileCertSSHKeyLine.Match(line)
	}
	return false
}

type fileCertKey struct {
	Block     string
	Private   bool
	Algorithm string
	Bits      int
	Encrypted bool
}

type fileCertParsed struct {
	Certificates []*x509.Certificate
	Keys         []fileCertKey
	Warnings     []string
	Blocks       int
	// Dropped는 경고 상한 때문에 적지 않은 경고의 수다.
	Dropped int
}

func fileCertInspect(ctx context.Context, f *fileFacts) fileOutput {
	data, err := fileCertRead(ctx, f)
	switch {
	case errors.Is(err, errFileCertTooLarge):
		return fileOutput{
			Metrics:  map[string]any{"cert_too_large": true},
			Sections: []fileSection{{Title: T("file.cert.heading"), Lines: []fileLine{{Label: T("file.cert.label.note"), Value: T("file.cert.too_large")}}}},
		}
	case err != nil:
		return fileOutput{Warnings: []string{T("file.cert.unreadable", err.Error())}}
	}
	parsed := fileCertParse(data, f.Type)
	return fileCertOutput(f, parsed)
}

func fileCertRead(ctx context.Context, f *fileFacts) ([]byte, error) {
	info := f.Target
	if info == nil {
		info = f.Info
	}
	if info != nil && info.Size() > checkCertMaxSize {
		return nil, errFileCertTooLarge
	}
	var data []byte
	// --full이어도 인증서 파일의 상한은 넘지 않는다. 읽는 동안 자란 파일도 여기서 멈춘다.
	_, err := fileReadWhole(ctx, f, checkCertMaxSize, func(chunk []byte) error {
		if len(data)+len(chunk) > checkCertMaxSize {
			return errFileCertTooLarge
		}
		data = append(data, chunk...)
		return nil
	})
	return data, err
}

// fileCertParse는 PEM 블록을 하나씩 떼어 읽는다. pem.Decode는 깨진 블록을 말없이 건너뛰므로 BEGIN과 END 줄을 직접
// 찾고, 그 사이를 Decode해서 깨진 블록의 종류와 순서를 알린다. END를 찾는 위치는 앞으로만 가므로 END 없는 BEGIN이
// 반복돼도 입력 크기에 비례해서 끝난다.
func fileCertParse(data []byte, fileType string) fileCertParsed {
	var parsed fileCertParsed
	endMarker := []byte("-----END ")
	// nextEnd는 지금 위치 뒤의 첫 END 표시다. -1이면 더 없다. -2는 아직 찾지 않았다.
	nextEnd := -2
	for pos := 0; pos < len(data); {
		begin := fileCertNextBegin(data[pos:])
		if begin < 0 {
			break
		}
		start := pos + begin
		lineEnd := len(data)
		if newline := bytes.IndexByte(data[start:], '\n'); newline >= 0 {
			lineEnd = start + newline
		}
		blockType := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(string(data[start+len("-----BEGIN "):lineEnd])), "-----"))
		parsed.Blocks++
		index := parsed.Blocks
		pos = lineEnd
		if nextEnd == -2 || (nextEnd >= 0 && nextEnd < lineEnd) {
			nextEnd = -1
			if found := bytes.Index(data[lineEnd:], endMarker); found >= 0 {
				nextEnd = lineEnd + found
			}
		}
		footer := []byte("-----END " + blockType + "-----")
		// 다음 BEGIN이 END보다 앞서면 이 블록은 끝나지 않은 것이다.
		following := fileCertNextBegin(data[lineEnd:])
		if nextEnd < 0 || !bytes.HasPrefix(data[nextEnd:], footer) || (following >= 0 && lineEnd+following < nextEnd) {
			parsed.warn(T("file.cert.warning.block_corrupt", index, blockType))
			continue
		}
		pos = nextEnd + len(footer)
		block, _ := pem.Decode(data[start:pos])
		if block == nil {
			parsed.warn(T("file.cert.warning.block_corrupt", index, blockType))
			continue
		}
		fileCertParseBlock(&parsed, index, block)
	}
	if parsed.Blocks == 0 {
		switch {
		case fileType == "der_certificate":
			if certificate, err := x509.ParseCertificate(data); err == nil {
				parsed.Certificates = append(parsed.Certificates, certificate)
			} else {
				parsed.warn(T("file.cert.warning.der"))
			}
		case fileType == "text":
			fileCertParseSSHPublic(&parsed, data)
		}
	}
	return parsed
}

// warn은 경고를 fileCertShownMax개까지만 모은다. 깨진 블록이 수만 개여도 출력이 넘치지 않는다.
func (parsed *fileCertParsed) warn(message string) {
	if len(parsed.Warnings) < fileCertShownMax {
		parsed.Warnings = append(parsed.Warnings, message)
		return
	}
	parsed.Dropped++
}

func fileCertNextBegin(data []byte) int {
	marker := []byte("-----BEGIN ")
	for offset := 0; offset < len(data); {
		index := bytes.Index(data[offset:], marker)
		if index < 0 {
			return -1
		}
		index += offset
		if index == 0 || data[index-1] == '\n' {
			return index
		}
		offset = index + len(marker)
	}
	return -1
}

func fileCertParseBlock(parsed *fileCertParsed, index int, block *pem.Block) {
	if block.Type == "CERTIFICATE" || block.Type == "TRUSTED CERTIFICATE" {
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			parsed.warn(T("file.cert.warning.certificate", index, block.Type))
			return
		}
		parsed.Certificates = append(parsed.Certificates, certificate)
		return
	}
	isPrivate := strings.HasSuffix(block.Type, "PRIVATE KEY")
	isPublic := block.Type == "PUBLIC KEY" || block.Type == "RSA PUBLIC KEY"
	if !isPrivate && !isPublic {
		return
	}
	key, err := fileCertParseKey(block)
	if err != nil {
		parsed.warn(T("file.cert.warning.key", index, block.Type))
		return
	}
	parsed.Keys = append(parsed.Keys, key)
}

// fileCertParseKey는 키를 메모리에서만 읽고 종류와 보호 여부만 돌려준다. 오류는 내용을 담지 않은 고정 값으로 바꾼다.
func fileCertParseKey(block *pem.Block) (fileCertKey, error) {
	key := fileCertKey{Block: block.Type, Private: strings.HasSuffix(block.Type, "PRIVATE KEY")}
	switch block.Type {
	case "ENCRYPTED PRIVATE KEY":
		key.Encrypted = true
		return key, nil
	case "OPENSSH PRIVATE KEY":
		return fileCertParseOpenSSH(key, block)
	case "PUBLIC KEY":
		public, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return key, errFileCertKeyUnreadable
		}
		key.Algorithm, key.Bits = fileCertPublicKeyInfo(public)
		return key, nil
	case "RSA PUBLIC KEY":
		public, err := x509.ParsePKCS1PublicKey(block.Bytes)
		if err != nil {
			return key, errFileCertKeyUnreadable
		}
		key.Algorithm, key.Bits = fileCertPublicKeyInfo(public)
		return key, nil
	}
	// 오래된 PEM 암호화(Proc-Type)는 본문을 읽을 수 없으므로 블록 종류로 알고리즘만 정한다.
	if strings.Contains(block.Headers["Proc-Type"], "ENCRYPTED") {
		key.Encrypted = true
		switch block.Type {
		case "RSA PRIVATE KEY":
			key.Algorithm = "RSA"
		case "EC PRIVATE KEY":
			key.Algorithm = "ECDSA"
		}
		return key, nil
	}
	var private any
	var err error
	switch block.Type {
	case "RSA PRIVATE KEY":
		private, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		private, err = x509.ParseECPrivateKey(block.Bytes)
	case "PRIVATE KEY":
		private, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	default:
		return key, errFileCertKeyUnreadable
	}
	if err != nil {
		return key, errFileCertKeyUnreadable
	}
	key.Algorithm, key.Bits = fileCertPrivateKeyInfo(private)
	return key, nil
}

func fileCertParseOpenSSH(key fileCertKey, block *pem.Block) (fileCertKey, error) {
	private, err := ssh.ParseRawPrivateKey(pem.EncodeToMemory(block))
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		key.Encrypted = true
		if missing.PublicKey != nil {
			if crypto, ok := missing.PublicKey.(ssh.CryptoPublicKey); ok {
				key.Algorithm, key.Bits = fileCertPublicKeyInfo(crypto.CryptoPublicKey())
			}
		}
		return key, nil
	}
	if err != nil {
		return key, errFileCertKeyUnreadable
	}
	key.Algorithm, key.Bits = fileCertPrivateKeyInfo(private)
	return key, nil
}

func fileCertPrivateKeyInfo(private any) (string, int) {
	switch key := private.(type) {
	case *rsa.PrivateKey:
		return "RSA", key.N.BitLen()
	case *ecdsa.PrivateKey:
		return "ECDSA", key.Curve.Params().BitSize
	case ed25519.PrivateKey, *ed25519.PrivateKey:
		return "Ed25519", 256
	}
	return "unknown", 0
}

func fileCertPublicKeyInfo(public any) (string, int) {
	switch key := public.(type) {
	case *rsa.PublicKey:
		return "RSA", key.N.BitLen()
	case *ecdsa.PublicKey:
		return "ECDSA", key.Curve.Params().BitSize
	case ed25519.PublicKey:
		return "Ed25519", 256
	}
	return "unknown", 0
}

// fileCertParseSSHPublic은 authorized_keys와 .pub 파일의 키 줄을 읽는다. 주석과 옵션은 쓰지 않는다.
func fileCertParseSSHPublic(parsed *fileCertParsed, data []byte) {
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		public, _, _, _, err := ssh.ParseAuthorizedKey(line)
		if err != nil {
			parsed.warn(T("file.cert.warning.key", len(parsed.Keys)+1, "ssh public key"))
			continue
		}
		key := fileCertKey{Block: "ssh public key"}
		if crypto, ok := public.(ssh.CryptoPublicKey); ok {
			key.Algorithm, key.Bits = fileCertPublicKeyInfo(crypto.CryptoPublicKey())
		}
		if key.Algorithm == "" || key.Algorithm == "unknown" {
			key.Algorithm = public.Type()
		}
		parsed.Keys = append(parsed.Keys, key)
	}
}

type fileCertSAN struct{ Kind, Value string }

func fileCertSANs(certificate *x509.Certificate) []fileCertSAN {
	var sans []fileCertSAN
	for _, name := range certificate.DNSNames {
		sans = append(sans, fileCertSAN{"dns", name})
	}
	for _, ip := range certificate.IPAddresses {
		sans = append(sans, fileCertSAN{"ip", net.IP(ip).String()})
	}
	for _, mail := range certificate.EmailAddresses {
		sans = append(sans, fileCertSAN{"email", mail})
	}
	for _, uri := range certificate.URIs {
		sans = append(sans, fileCertSAN{"uri", uri.String()})
	}
	return sans
}

func fileCertDays(certificate *x509.Certificate, now time.Time) int {
	return int(certificate.NotAfter.Sub(now).Hours() / 24)
}

func fileCertOutput(f *fileFacts, parsed fileCertParsed) fileOutput {
	now := time.Now()
	if f.Src != nil && f.Src.Now != nil {
		now = f.Src.Now()
	}
	output := fileOutput{Metrics: map[string]any{}, Warnings: parsed.Warnings}
	if parsed.Dropped > 0 {
		output.Warnings = append(output.Warnings, T("file.cert.warning.more", parsed.Dropped))
	}
	total := len(parsed.Certificates)
	var certMetrics []map[string]any
	var earliest *x509.Certificate
	hiddenSoon := 0
	for index, certificate := range parsed.Certificates {
		if earliest == nil || certificate.NotAfter.Before(earliest.NotAfter) {
			earliest = certificate
		}
		days := fileCertDays(certificate, now)
		expired := !certificate.NotAfter.After(now)
		soon := !expired && days < certificateWarnDays
		notYet := certificate.NotBefore.After(now)
		if index >= fileCertShownMax {
			if expired || soon || notYet {
				hiddenSoon++
			}
			continue
		}
		ordinal := index + 1
		switch {
		case expired:
			output.Warnings = append(output.Warnings, T("file.cert.warning.expired", ordinal, certificate.NotAfter.UTC().Format(time.DateOnly)))
		case soon:
			output.Warnings = append(output.Warnings, T("file.cert.warning.expiring", ordinal, days, certificate.NotAfter.UTC().Format(time.DateOnly)))
		}
		if notYet {
			output.Warnings = append(output.Warnings, T("file.cert.warning.not_yet", ordinal, certificate.NotBefore.UTC().Format(time.RFC3339)))
		}
		algorithm, bits := fileCertPublicKeyInfo(certificate.PublicKey)
		if algorithm == "unknown" {
			algorithm = certificate.PublicKeyAlgorithm.String()
		}
		sans := fileCertSANs(certificate)
		shown := sans[:min(len(sans), fileCertSANMax)]
		san := map[string]any{"total": len(sans), "dns": []string{}, "ip": []string{}, "email": []string{}, "uri": []string{}}
		for _, entry := range shown {
			san[entry.Kind] = append(san[entry.Kind].([]string), entry.Value)
		}
		selfSigned := bytes.Equal(certificate.RawSubject, certificate.RawIssuer) &&
			certificate.CheckSignature(certificate.SignatureAlgorithm, certificate.RawTBSCertificate, certificate.Signature) == nil
		certMetrics = append(certMetrics, map[string]any{
			"subject": certificate.Subject.String(), "issuer": certificate.Issuer.String(), "serial": certificate.SerialNumber.Text(16),
			"not_before": certificate.NotBefore.UTC().Format(time.RFC3339), "not_after": certificate.NotAfter.UTC().Format(time.RFC3339),
			"days_left": days, "key_algorithm": algorithm, "key_bits": bits, "is_ca": certificate.IsCA, "self_signed": selfSigned, "san": san,
		})
		title := T("file.cert.title_certificate", ordinal, total)
		validity := certificate.NotAfter.UTC().Format(time.RFC3339)
		switch {
		case expired:
			validity += " (" + T("file.cert.expired_days", -days) + ")"
		default:
			validity += " (" + T("file.cert.days_left", days) + ")"
		}
		before := certificate.NotBefore.UTC().Format(time.RFC3339)
		if notYet {
			before += " (" + T("file.cert.not_yet") + ")"
		}
		lines := []fileLine{
			{T("file.cert.label.subject"), certificate.Subject.String()},
			{T("file.cert.label.issuer"), certificate.Issuer.String()},
			{T("file.cert.label.serial"), certificate.SerialNumber.Text(16)},
			{T("file.cert.label.not_before"), before},
			{T("file.cert.label.not_after"), validity},
			{T("file.cert.label.key"), fileCertAlgorithmText(algorithm, bits)},
			{T("file.cert.label.ca"), fileCertYesNo(certificate.IsCA)},
			{T("file.cert.label.self_signed"), fileCertYesNo(selfSigned)},
		}
		for _, kind := range []string{"dns", "ip", "email", "uri"} {
			if values, _ := san[kind].([]string); len(values) > 0 {
				lines = append(lines, fileLine{T("file.cert.label.san_" + kind), strings.Join(values, ", ")})
			}
		}
		if len(sans) > len(shown) {
			lines = append(lines, fileLine{T("file.cert.label.san_more"), T("file.cert.san_shown", len(shown), len(sans))})
		}
		output.Sections = append(output.Sections, fileSection{Title: title, Lines: lines})
	}
	if hiddenSoon > 0 {
		output.Warnings = append(output.Warnings, T("file.cert.warning.hidden", hiddenSoon, certificateWarnDays))
	}
	if total > 0 {
		output.Metrics["cert_count"] = total
		output.Metrics["cert_certificates"] = certMetrics
		output.Metrics["cert_not_after"] = earliest.NotAfter.UTC().Format(time.RFC3339)
		output.Metrics["cert_days_left"] = fileCertDays(earliest, now)
		if total > fileCertShownMax {
			output.Sections = append(output.Sections, fileSection{Lines: []fileLine{{T("file.cert.label.note"), T("file.cert.shown", fileCertShownMax, total)}}})
		}
	}
	if len(parsed.Keys) > 0 {
		var keyMetrics []map[string]any
		section := fileSection{Title: T("file.cert.title_keys", len(parsed.Keys))}
		for index, key := range parsed.Keys {
			if index >= fileCertShownMax {
				break
			}
			keyMetrics = append(keyMetrics, map[string]any{"type": key.Algorithm, "bits": key.Bits, "encrypted": key.Encrypted, "private": key.Private, "block": key.Block})
			label, value := T("file.cert.label.public_key"), fileCertAlgorithmText(key.Algorithm, key.Bits)
			if key.Private {
				label = T("file.cert.label.private_key")
				value += ", " + T("file.cert.protection", fileCertProtection(key.Encrypted))
			}
			section.Lines = append(section.Lines, fileLine{label, value})
		}
		if len(parsed.Keys) > fileCertShownMax {
			section.Lines = append(section.Lines, fileLine{T("file.cert.label.note"), T("file.cert.shown", fileCertShownMax, len(parsed.Keys))})
		}
		output.Metrics["cert_key_count"] = len(parsed.Keys)
		output.Metrics["cert_keys"] = keyMetrics
		output.Sections = append(output.Sections, section)
	}
	if total == 0 && len(parsed.Keys) == 0 && len(parsed.Warnings) == 0 {
		output.Sections = append(output.Sections, fileSection{Title: T("file.cert.heading"), Lines: []fileLine{{T("file.cert.label.note"), T("file.cert.none")}}})
	}
	return output
}

func fileCertAlgorithmText(algorithm string, bits int) string {
	switch {
	case algorithm == "":
		return T("file.cert.unknown_algorithm")
	case bits > 0:
		return fmt.Sprintf("%s %s", algorithm, T("file.cert.bits", bits))
	}
	return algorithm
}

func fileCertYesNo(value bool) string {
	if value {
		return T("file.cert.yes")
	}
	return T("file.cert.no")
}

func fileCertProtection(encrypted bool) string {
	if encrypted {
		return T("file.cert.encrypted")
	}
	return T("file.cert.not_encrypted")
}
