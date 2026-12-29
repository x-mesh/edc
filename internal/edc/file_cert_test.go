package edc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// fileCertTemplate은 인증서 만들기에 쓰는 틀이다. mutate로 SAN과 유효 기간을 바꾼다.
func fileCertTemplate(name string, serial int64, mutate func(*x509.Certificate)) *x509.Certificate {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: name, Organization: []string{"edc test"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(90 * 24 * time.Hour),
	}
	if mutate != nil {
		mutate(template)
	}
	return template
}

func fileCertMake(t *testing.T, template *x509.Certificate) (der []byte, key *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err = x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der, key
}

func fileCertPEM(blockType string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
}

// fileCertBody는 PEM 블록 본문의 base64다. 출력 어디에도 나오면 안 된다.
func fileCertBody(block []byte) string {
	lines := strings.Split(strings.TrimSpace(string(block)), "\n")
	return strings.Join(lines[1:len(lines)-1], "")
}

// fileCertAssertNoKey는 본문의 12글자 창이 하나라도 출력에 있으면 실패한다. 한 줄에 16바이트씩 찍는 덤프도 잡는다.
func fileCertAssertNoKey(t *testing.T, name, output, body string) {
	t.Helper()
	const window = 12
	for i := 0; i+window <= len(body); i++ {
		if strings.Contains(output, body[i:i+window]) {
			t.Fatalf("%s: key body leaked into the output at %d", name, i)
		}
	}
}

func fileCertRun(t *testing.T, path string, args ...string) (Result, string) {
	t.Helper()
	fileTestInspectors(t, fileCertInspector)
	_, report := fileTestJSON(t, nil, append(args, path)...)
	_, terminal := fileTestTerminal(t, nil, append(args, path)...)
	return fileTestOne(t, report), terminal
}

func fileCertList(t *testing.T, result Result, key string) []map[string]interface{} {
	t.Helper()
	raw, _ := result.Metrics[key].([]interface{})
	list := make([]map[string]interface{}, 0, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]interface{})
		if !ok {
			t.Fatalf("%s item is not an object: %#v", key, item)
		}
		list = append(list, entry)
	}
	return list
}

func TestFileCertLeafWithSANs(t *testing.T) {
	template := fileCertTemplate("leaf.example.com", 4242, func(c *x509.Certificate) {
		c.DNSNames = []string{"leaf.example.com", "www.example.com"}
		c.IPAddresses = []net.IP{net.ParseIP("10.0.0.7"), net.ParseIP("2001:db8::1")}
		c.EmailAddresses = []string{"ops@example.com"}
		c.URIs = []*url.URL{{Scheme: "spiffe", Host: "example.com", Path: "/svc"}}
	})
	der, _ := fileCertMake(t, template)
	path := fileTestWrite(t, t.TempDir(), "leaf.pem", fileCertPEM("CERTIFICATE", der))
	result, terminal := fileCertRun(t, path)
	certs := fileCertList(t, result, "cert_certificates")
	if result.Status != StatusPass || len(certs) != 1 || result.Metrics["cert_count"] != float64(1) {
		t.Fatalf("result: %+v", result)
	}
	cert := certs[0]
	if !strings.Contains(fmt.Sprint(cert["subject"]), "leaf.example.com") || cert["issuer"] != cert["subject"] || cert["self_signed"] != true || cert["is_ca"] != false {
		t.Fatalf("cert: %+v", cert)
	}
	if cert["serial"] != "1092" || cert["key_algorithm"] != "ECDSA" || cert["key_bits"] != float64(256) || cert["days_left"] != float64(89) {
		t.Fatalf("cert: %+v", cert)
	}
	san, _ := cert["san"].(map[string]interface{})
	if san["total"] != float64(6) || fmt.Sprint(san["dns"]) != "[leaf.example.com www.example.com]" || fmt.Sprint(san["ip"]) != "[10.0.0.7 2001:db8::1]" ||
		fmt.Sprint(san["email"]) != "[ops@example.com]" || fmt.Sprint(san["uri"]) != "[spiffe://example.com/svc]" {
		t.Fatalf("san: %+v", san)
	}
	for _, want := range []string{"leaf.example.com", "www.example.com", "10.0.0.7", "ops@example.com", "spiffe://example.com/svc", "89 days left"} {
		if !strings.Contains(terminal, want) {
			t.Fatalf("terminal lacks %q:\n%s", want, terminal)
		}
	}
}

func TestFileCertBundleShowsTenOfTwelve(t *testing.T) {
	var bundle []byte
	for i := 1; i <= 12; i++ {
		der, _ := fileCertMake(t, fileCertTemplate(fmt.Sprintf("bundle-%02d", i), int64(i), nil))
		bundle = append(bundle, fileCertPEM("CERTIFICATE", der)...)
	}
	path := fileTestWrite(t, t.TempDir(), "bundle.pem", bundle)
	result, terminal := fileCertRun(t, path)
	if got := len(fileCertList(t, result, "cert_certificates")); got != 10 || result.Metrics["cert_count"] != float64(12) {
		t.Fatalf("shown %d metrics %+v", got, result.Metrics)
	}
	if !strings.Contains(terminal, "bundle-10") || strings.Contains(terminal, "bundle-11") || !strings.Contains(terminal, "10 of 12") {
		t.Fatalf("terminal:\n%s", terminal)
	}
}

func TestFileCertSANLimitedToTwenty(t *testing.T) {
	var names []string
	for i := 0; i < 25; i++ {
		names = append(names, fmt.Sprintf("h%02d.example.com", i))
	}
	der, _ := fileCertMake(t, fileCertTemplate("many", 1, func(c *x509.Certificate) { c.DNSNames = names }))
	path := fileTestWrite(t, t.TempDir(), "many.crt", fileCertPEM("CERTIFICATE", der))
	result, terminal := fileCertRun(t, path)
	san, _ := fileCertList(t, result, "cert_certificates")[0]["san"].(map[string]interface{})
	if dns, _ := san["dns"].([]interface{}); len(dns) != 20 || san["total"] != float64(25) {
		t.Fatalf("san: %+v", san)
	}
	if !strings.Contains(terminal, "20 of 25") || strings.Contains(terminal, "h24.example.com") {
		t.Fatalf("terminal:\n%s", terminal)
	}
}

func TestFileCertDER(t *testing.T) {
	der, _ := fileCertMake(t, fileCertTemplate("der.example.com", 7, nil))
	path := fileTestWrite(t, t.TempDir(), "leaf.der", der)
	result, terminal := fileCertRun(t, path)
	certs := fileCertList(t, result, "cert_certificates")
	if len(certs) != 1 || !strings.Contains(terminal, "der.example.com") || result.Status != StatusPass {
		t.Fatalf("result %+v\n%s", result, terminal)
	}
}

func TestFileCertExpiryWarnings(t *testing.T) {
	for _, row := range []struct {
		name   string
		mutate func(*x509.Certificate)
		want   string
	}{
		{"ten days", func(c *x509.Certificate) { c.NotAfter = time.Now().Add(10*24*time.Hour + time.Hour) }, "expires in 10 days"},
		{"expired", func(c *x509.Certificate) {
			c.NotBefore, c.NotAfter = time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour)
		}, "expired on"},
		{"not yet valid", func(c *x509.Certificate) {
			c.NotBefore, c.NotAfter = time.Now().Add(48*time.Hour), time.Now().Add(96*24*time.Hour)
		}, "not valid until"},
	} {
		t.Run(row.name, func(t *testing.T) {
			der, _ := fileCertMake(t, fileCertTemplate(row.name, 1, row.mutate))
			path := fileTestWrite(t, t.TempDir(), "c.pem", fileCertPEM("CERTIFICATE", der))
			result, terminal := fileCertRun(t, path)
			if result.Status != StatusWarn || !strings.Contains(strings.Join(result.Warnings, "|"), row.want) || !strings.Contains(terminal, row.want) {
				t.Fatalf("status %s warnings %q\n%s", result.Status, result.Warnings, terminal)
			}
		})
	}
}

func TestFileCertCorruptBlockKeepsTheOthers(t *testing.T) {
	good, _ := fileCertMake(t, fileCertTemplate("good.example.com", 1, nil))
	other, _ := fileCertMake(t, fileCertTemplate("other.example.com", 2, nil))
	content := string(fileCertPEM("CERTIFICATE", good)) +
		"-----BEGIN CERTIFICATE-----\n!!!not base64!!!\n-----END CERTIFICATE-----\n" +
		string(fileCertPEM("CERTIFICATE", []byte("valid base64 but not a certificate"))) +
		string(fileCertPEM("CERTIFICATE", other))
	path := fileTestWrite(t, t.TempDir(), "mixed.pem", []byte(content))
	result, terminal := fileCertRun(t, path)
	warnings := strings.Join(result.Warnings, "|")
	if result.Status != StatusWarn || len(fileCertList(t, result, "cert_certificates")) != 2 {
		t.Fatalf("result: %+v", result)
	}
	if !strings.Contains(warnings, "PEM block 2 (CERTIFICATE)") || !strings.Contains(warnings, "PEM block 3 (CERTIFICATE)") {
		t.Fatalf("warnings: %q", result.Warnings)
	}
	if !strings.Contains(terminal, "good.example.com") || !strings.Contains(terminal, "other.example.com") {
		t.Fatalf("terminal:\n%s", terminal)
	}
}

func TestFileCertTooLargeIsNotParsed(t *testing.T) {
	der, _ := fileCertMake(t, fileCertTemplate("big.example.com", 1, nil))
	content := append(fileCertPEM("CERTIFICATE", der), []byte(strings.Repeat("# padding\n", checkCertMaxSize/10))...)
	path := fileTestWrite(t, t.TempDir(), "big.pem", content)
	for _, args := range [][]string{nil, {"--full"}} {
		result, terminal := fileCertRun(t, path, args...)
		if _, ok := result.Metrics["cert_certificates"]; ok || !strings.Contains(terminal, "too large to be a certificate file") || strings.Contains(terminal, "big.example.com") {
			t.Fatalf("args %v: result %+v\n%s", args, result, terminal)
		}
	}
}

func TestFileCertSkipsOtherFiles(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "notes.txt", []byte("hello\n"))
	result, _ := fileCertRun(t, path)
	for key := range result.Metrics {
		if strings.HasPrefix(key, "cert_") {
			t.Fatalf("a text file got %s", key)
		}
	}
}

// fileCertKeys는 같은 종류별 키를 만들어 PEM 파일 내용과 본문을 돌려준다.
type fileCertKeyCase struct {
	name      string
	content   []byte
	wantType  string
	wantBits  float64
	encrypted bool
}

func fileCertKeyCases(t *testing.T) []fileCertKeyCase {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8 := func(key crypto.PrivateKey) []byte {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return fileCertPEM("PRIVATE KEY", der)
	}
	sec1, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	openssh := func(key crypto.PrivateKey, passphrase string) []byte {
		var block *pem.Block
		var err error
		if passphrase == "" {
			block, err = ssh.MarshalPrivateKey(key, "")
		} else {
			block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte(passphrase))
		}
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(block)
	}
	legacy := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-128-CBC,00112233445566778899AABBCCDDEEFF"},
		Bytes: []byte("secretsecretsecretsecretsecretsecretsecretsecret")})
	return []fileCertKeyCase{
		{"pkcs1 rsa", fileCertPEM("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey)), "RSA", 2048, false},
		{"sec1 ec", fileCertPEM("EC PRIVATE KEY", sec1), "ECDSA", 384, false},
		{"pkcs8 rsa", pkcs8(rsaKey), "RSA", 2048, false},
		{"pkcs8 ecdsa", pkcs8(ecKey), "ECDSA", 384, false},
		{"pkcs8 ed25519", pkcs8(edKey), "Ed25519", 256, false},
		{"pkcs8 encrypted", fileCertPEM("ENCRYPTED PRIVATE KEY", []byte("0123456789abcdef0123456789abcdef0123456789abcdef")), "", 0, true},
		{"legacy encrypted", legacy, "RSA", 0, true},
		{"openssh ed25519", openssh(edKey, ""), "Ed25519", 256, false},
		{"openssh rsa", openssh(rsaKey, ""), "RSA", 2048, false},
		{"openssh ecdsa", openssh(ecKey, ""), "ECDSA", 384, false},
		{"openssh passphrase", openssh(edKey, "hunter2"), "Ed25519", 256, true},
	}
}

func TestFileCertKeysReportTypeAndProtectionOnly(t *testing.T) {
	for _, row := range fileCertKeyCases(t) {
		t.Run(row.name, func(t *testing.T) {
			path := fileTestWrite(t, t.TempDir(), "id.key", row.content)
			body := fileCertBody(row.content)
			for _, args := range [][]string{nil, {"-v"}, {"--redact"}, {"-v", "--redact"}} {
				result, terminal := fileCertRun(t, path, args...)
				keys := fileCertList(t, result, "cert_keys")
				if len(keys) != 1 || keys[0]["encrypted"] != row.encrypted || (row.wantType != "" && keys[0]["type"] != row.wantType) || keys[0]["bits"] != row.wantBits {
					t.Fatalf("args %v keys: %+v", args, keys)
				}
				data, _ := json.Marshal(result)
				fileCertAssertNoKey(t, row.name+" terminal", terminal, body)
				fileCertAssertNoKey(t, row.name+" json", string(data), body)
			}
		})
	}
}

func TestFileCertKeyAndCertificateInOneFile(t *testing.T) {
	der, key := fileCertMake(t, fileCertTemplate("pair.example.com", 1, nil))
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := fileCertPEM("PRIVATE KEY", keyDER)
	path := fileTestWrite(t, t.TempDir(), "pair.pem", append(fileCertPEM("CERTIFICATE", der), keyPEM...))
	result, terminal := fileCertRun(t, path, "-v")
	if len(fileCertList(t, result, "cert_certificates")) != 1 || len(fileCertList(t, result, "cert_keys")) != 1 || !strings.Contains(terminal, "pair.example.com") {
		t.Fatalf("result %+v\n%s", result, terminal)
	}
	data, _ := json.Marshal(result)
	fileCertAssertNoKey(t, "terminal", terminal, fileCertBody(keyPEM))
	fileCertAssertNoKey(t, "json", string(data), fileCertBody(keyPEM))
	if strings.Contains(terminal+string(data), hex.EncodeToString(keyDER[:12])) {
		t.Fatal("key bytes leaked as hex")
	}
}

func TestFileCertCorruptKeyBlockGivesFixedMessage(t *testing.T) {
	der := []byte("corrupt-key-material-that-is-not-asn1-corrupt-key-material")
	path := fileTestWrite(t, t.TempDir(), "bad.key", fileCertPEM("RSA PRIVATE KEY", der))
	result, terminal := fileCertRun(t, path, "-v")
	warnings := strings.Join(result.Warnings, "|")
	if result.Status != StatusWarn || !strings.Contains(warnings, "PEM block 1 (RSA PRIVATE KEY): key not readable") {
		t.Fatalf("warnings: %q", result.Warnings)
	}
	data, _ := json.Marshal(result)
	fileCertAssertNoKey(t, "terminal", terminal, fileCertBody(fileCertPEM("RSA PRIVATE KEY", der)))
	if strings.Contains(terminal+string(data), "asn1") || strings.Contains(terminal+string(data), "corrupt-key") {
		t.Fatalf("parser error or key text leaked:\n%s\n%s", terminal, data)
	}
}

func TestFileCertPublicKeys(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkix, err := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(edPub)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, row := range []struct {
		name    string
		content []byte
		want    string
		bits    float64
	}{
		{"pub.pem", fileCertPEM("PUBLIC KEY", pkix), "RSA", 2048},
		{"id_ed25519.pub", append(ssh.MarshalAuthorizedKey(sshPub)[:len(ssh.MarshalAuthorizedKey(sshPub))-1], []byte(" me@host\n")...), "Ed25519", 256},
	} {
		result, terminal := fileCertRun(t, fileTestWrite(t, dir, row.name, row.content))
		keys := fileCertList(t, result, "cert_keys")
		if len(keys) != 1 || keys[0]["type"] != row.want || keys[0]["bits"] != row.bits || keys[0]["encrypted"] != false || !strings.Contains(terminal, row.want) {
			t.Fatalf("%s: keys %+v\n%s", row.name, keys, terminal)
		}
	}
}

func TestFileCertAuthorizedKeysLineWithOptions(t *testing.T) {
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(edPub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	dir := t.TempDir()
	for name, content := range map[string]string{
		"options":          "from=\"10.0.0.1, 10.0.0.2\",no-pty " + line + " deploy@host\n",
		"comment then key": "# deploy keys\n\ncommand=\"/bin/true\" " + line + "\n",
	} {
		result, _ := fileCertRun(t, fileTestWrite(t, dir, strings.ReplaceAll(name, " ", "_")+"_authorized_keys", []byte(content)))
		keys := fileCertList(t, result, "cert_keys")
		if len(keys) != 1 || keys[0]["type"] != "Ed25519" {
			t.Fatalf("%s: keys %+v", name, keys)
		}
	}
}

func TestFileCertRSAPublicKeyBlock(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := fileTestWrite(t, t.TempDir(), "rsa.pub.pem", fileCertPEM("RSA PUBLIC KEY", x509.MarshalPKCS1PublicKey(&rsaKey.PublicKey)))
	result, _ := fileCertRun(t, path)
	keys := fileCertList(t, result, "cert_keys")
	if len(keys) != 1 || keys[0]["type"] != "RSA" || keys[0]["bits"] != float64(2048) || keys[0]["private"] != false {
		t.Fatalf("keys: %+v", keys)
	}
}

func TestFileCertBrokenDERWarns(t *testing.T) {
	der, _ := fileCertMake(t, fileCertTemplate("der.example.com", 1, nil))
	broken := append([]byte(nil), der...)
	for i := len(broken) - 20; i < len(broken); i++ {
		broken[i] ^= 0xff
	}
	broken = broken[:len(broken)-5]
	path := fileTestWrite(t, t.TempDir(), "broken.der", broken)
	result, _ := fileCertRun(t, path)
	if result.Status != StatusWarn || !strings.Contains(strings.Join(result.Warnings, "|"), "DER certificate") {
		t.Fatalf("result: %+v", result)
	}
}

// 끝나지 않은 BEGIN이 반복되면 블록마다 남은 데이터 전체에서 END를 찾기 쉽다. 그러면 입력 크기의 제곱에 비례한다.
// 절대 시간은 공유 CI runner의 부하에 따라 바뀌므로, 입력을 8배로 늘렸을 때 걸린 시간의 비율을 잰다.
// 선형이면 약 8배, 제곱이면 약 64배다. 기준 24배는 둘 사이에 있어, CPU를 나눠 쓰는 호스트에서 잰 선형 15배와 제곱 38배에서도 판정이 맞다.
// 입력을 4배로 늘리면 선형 4배와 제곱 16배 사이가 좁아, 공유 runner에서 선형이 8배 기준을 넘은 적이 있다.
// 두 크기를 번갈아 재고 각각 가장 빠른 실행을 써서 GC와 스케줄링 잡음을 줄인다. 큰 입력은 오래 걸려 부하가 몰린 동안 한 번도 방해 없이
// 끝나지 못할 수 있으므로(선형이 29.5배로 나온 적이 있다), 다섯 번 뒤에도 기준을 넘으면 더 잰다. 제곱이면 더 재도 기준 아래로 내려가지 않는다.
func TestFileCertRepeatedBeginWithoutEndIsLinear(t *testing.T) {
	const line = "-----BEGIN CERTIFICATE-----\n"
	measure := func(lines int) time.Duration {
		data := []byte(strings.Repeat(line, lines))
		started := time.Now()
		parsed := fileCertParse(data, "pem")
		elapsed := time.Since(started)
		if parsed.Blocks != lines || len(parsed.Warnings) > fileCertShownMax+1 {
			t.Fatalf("blocks %d of %d, warnings %d", parsed.Blocks, lines, len(parsed.Warnings))
		}
		return elapsed
	}
	full := checkCertMaxSize / len(line)
	small, large := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	ratio, started := 0.0, time.Now()
	for round := 1; round <= 5 || ratio > 24 && round <= 30 && time.Since(started) < 30*time.Second; round++ {
		small, large = min(small, measure(full/8)), min(large, measure(full))
		ratio = float64(large) / float64(small)
	}
	if ratio > 24 {
		t.Fatalf("parsing 8x the input took %.1fx as long (%s vs %s)", ratio, large, small)
	}
}

func TestFileCertHiddenCertificatesNotYetValidWarn(t *testing.T) {
	var bundle []byte
	for i := 1; i <= 12; i++ {
		i := i
		der, _ := fileCertMake(t, fileCertTemplate(fmt.Sprintf("b-%02d", i), int64(i), func(c *x509.Certificate) {
			if i == 11 {
				c.NotBefore, c.NotAfter = time.Now().Add(48*time.Hour), time.Now().Add(96*24*time.Hour)
			}
		}))
		bundle = append(bundle, fileCertPEM("CERTIFICATE", der)...)
	}
	result, _ := fileCertRun(t, fileTestWrite(t, t.TempDir(), "b.pem", bundle))
	if result.Status != StatusWarn || !strings.Contains(strings.Join(result.Warnings, "|"), "not valid yet") {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileCertSelfSignedNeedsAValidSignature(t *testing.T) {
	keyA, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	parent := fileCertTemplate("same-name", 1, func(c *x509.Certificate) { c.IsCA, c.BasicConstraintsValid = true, true })
	child := fileCertTemplate("same-name", 2, nil)
	selfDER, err := x509.CreateCertificate(rand.Reader, parent, parent, &keyA.PublicKey, keyA)
	if err != nil {
		t.Fatal(err)
	}
	// 같은 DN을 가진 다른 키가 B의 인증서에 서명했다.
	issuedDER, err := x509.CreateCertificate(rand.Reader, child, parent, &keyB.PublicKey, keyA)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := fileCertRun(t, fileTestWrite(t, t.TempDir(), "two.pem", append(fileCertPEM("CERTIFICATE", selfDER), fileCertPEM("CERTIFICATE", issuedDER)...)))
	certs := fileCertList(t, result, "cert_certificates")
	if len(certs) != 2 || certs[0]["self_signed"] != true || certs[1]["self_signed"] != false {
		t.Fatalf("certs: %+v", certs)
	}
}
