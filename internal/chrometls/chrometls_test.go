package chrometls

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"slices"
	"sort"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
)

func TestHandshakeMatchesEmbeddedProfile(t *testing.T) {
	captured := captureClientHello(t, "example.test", []string{"h2", "http/1.1"})

	profileParts := parseHello(t, profile)
	capturedParts := parseHello(t, captured)

	profileCiphers := normalizeValues(profileParts.ciphers)
	capturedCiphers := normalizeValues(capturedParts.ciphers)
	if !slices.Equal(profileCiphers, capturedCiphers) {
		t.Fatalf("cipher suites differ:\nprofile  %v\ncaptured %v", profileCiphers, capturedCiphers)
	}

	profileSpec := specForTest(t, profile)
	capturedSpec := specForTest(t, captured)

	profileCurves := normalizeCurves(curvesForTest(t, profileSpec))
	capturedCurves := normalizeCurves(curvesForTest(t, capturedSpec))
	if !slices.Equal(profileCurves, capturedCurves) {
		t.Fatalf("supported groups differ:\nprofile  %v\ncaptured %v", profileCurves, capturedCurves)
	}

	profileSigAlgs := sigAlgsForTest(t, profileSpec)
	capturedSigAlgs := sigAlgsForTest(t, capturedSpec)
	if !slices.Equal(profileSigAlgs, capturedSigAlgs) {
		t.Fatalf("signature algorithms differ:\nprofile  %v\ncaptured %v", profileSigAlgs, capturedSigAlgs)
	}

	profileIDs := nonGREASEExtensionIDs(profileParts.order)
	capturedIDs := nonGREASEExtensionIDs(capturedParts.order)
	if !slices.Equal(profileIDs, capturedIDs) {
		t.Fatalf("extension IDs differ:\nprofile  %v\ncaptured %v", profileIDs, capturedIDs)
	}
	if got, want := greaseExtensionCount(capturedParts.order), greaseExtensionCount(profileParts.order); got != want {
		t.Fatalf("GREASE extension count = %d, want %d", got, want)
	}

	for _, id := range []uint16{0x44cd, 0xca34} {
		profileData := profileParts.extensions[id]
		capturedData := capturedParts.extensions[id]
		if len(profileData) != 1 || len(capturedData) != 1 {
			t.Fatalf("extension %#x count = %d, want 1", id, len(capturedData))
		}
		if !bytes.Equal(profileData[0], capturedData[0]) {
			t.Fatalf("extension %#x data differs:\nprofile  %x\ncaptured %x", id, profileData[0], capturedData[0])
		}
	}
	if ech := capturedParts.extensions[0xfe0d]; len(ech) != 1 || len(ech[0]) == 0 {
		t.Fatalf("ECH GREASE extension is missing")
	}

	if got := sniForTest(t, capturedParts); got != "example.test" {
		t.Fatalf("SNI = %q, want example.test", got)
	}
	if got := alpnForTest(t, capturedParts); !slices.Equal(got, []string{"h2", "http/1.1"}) {
		t.Fatalf("ALPN = %v, want [h2 http/1.1]", got)
	}
}

func TestHandshakeWithLocalTLSServer(t *testing.T) {
	cert := testCertificate(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	seen := make(chan *tls.ClientHelloInfo, 1)
	serverErr := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		srv := tls.Server(conn, &tls.Config{
			Certificates: []tls.Certificate{cert},
			NextProtos:   []string{"h2", "http/1.1"},
			GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
				seen <- h
				return nil, nil
			},
		})
		if err := srv.Handshake(); err != nil {
			serverErr <- err
			return
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(srv, buf); err != nil {
			serverErr <- err
			return
		}
		if string(buf) != "ping" {
			serverErr <- io.ErrUnexpectedEOF
			return
		}
		if _, err := srv.Write([]byte("pong")); err != nil {
			serverErr <- err
			return
		}
		serverErr <- nil
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tconn, alpn, err := Handshake(ctx, conn, "example.test", []string{"h2", "http/1.1"}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tconn.Close()
	if alpn != "h2" {
		t.Fatalf("ALPN = %q, want h2", alpn)
	}
	if _, err := tconn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(tconn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "pong" {
		t.Fatalf("response = %q, want pong", buf)
	}

	hello := <-seen
	if hello.ServerName != "example.test" {
		t.Fatalf("SNI = %q, want example.test", hello.ServerName)
	}
	if !slices.Equal(hello.SupportedProtos, []string{"h2", "http/1.1"}) {
		t.Fatalf("ALPN offer = %v, want [h2 http/1.1]", hello.SupportedProtos)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func captureClientHello(t *testing.T, host string, protos []string) []byte {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		header := make([]byte, 5)
		if _, err := io.ReadFull(conn, header); err != nil {
			got <- nil
			return
		}
		body := make([]byte, int(binary.BigEndian.Uint16(header[3:5])))
		if _, err := io.ReadFull(conn, body); err != nil {
			got <- nil
			return
		}
		got <- append(header, body...)
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, _ = Handshake(ctx, conn, host, protos, true)
	conn.Close()
	hello := <-got
	if hello == nil {
		t.Fatal("server did not capture a ClientHello")
	}
	return hello
}

type helloParts struct {
	ciphers    []uint16
	order      []uint16
	extensions map[uint16][][]byte
}

func parseHello(t *testing.T, raw []byte) helloParts {
	t.Helper()
	if len(raw) < 9+2+32+1 {
		t.Fatalf("ClientHello is %d bytes", len(raw))
	}
	recordLen := int(binary.BigEndian.Uint16(raw[3:5]))
	if len(raw) != 5+recordLen {
		t.Fatalf("record length = %d, have %d", recordLen, len(raw)-5)
	}
	body := raw[5:]
	if body[0] != 1 {
		t.Fatalf("handshake type = %d, want ClientHello", body[0])
	}
	bodyLen := int(body[1])<<16 | int(body[2])<<8 | int(body[3])
	body = body[4:]
	if len(body) != bodyLen {
		t.Fatalf("handshake length = %d, have %d", bodyLen, len(body))
	}
	offset := 2 + 32
	if offset+1 > len(body) {
		t.Fatal("truncated session id")
	}
	offset += 1 + int(body[offset])
	if offset+2 > len(body) {
		t.Fatal("truncated cipher suites")
	}
	cipherLen := int(binary.BigEndian.Uint16(body[offset : offset+2]))
	offset += 2
	if cipherLen%2 != 0 || offset+cipherLen > len(body) {
		t.Fatalf("cipher suite length = %d", cipherLen)
	}
	ciphers := make([]uint16, 0, cipherLen/2)
	for i := 0; i < cipherLen; i += 2 {
		ciphers = append(ciphers, binary.BigEndian.Uint16(body[offset+i:offset+i+2]))
	}
	offset += cipherLen
	if offset+1 > len(body) {
		t.Fatal("truncated compression methods")
	}
	offset += 1 + int(body[offset])
	if offset+2 > len(body) {
		t.Fatal("truncated extensions")
	}
	extLen := int(binary.BigEndian.Uint16(body[offset : offset+2]))
	offset += 2
	if offset+extLen != len(body) {
		t.Fatalf("extension length = %d, have %d", extLen, len(body)-offset)
	}
	parts := helloParts{ciphers: ciphers, extensions: map[uint16][][]byte{}}
	end := offset + extLen
	for offset < end {
		if offset+4 > end {
			t.Fatal("truncated extension header")
		}
		id := binary.BigEndian.Uint16(body[offset : offset+2])
		n := int(binary.BigEndian.Uint16(body[offset+2 : offset+4]))
		offset += 4
		if offset+n > end {
			t.Fatalf("extension %#x length = %d", id, n)
		}
		parts.order = append(parts.order, id)
		parts.extensions[id] = append(parts.extensions[id], body[offset:offset+n])
		offset += n
	}
	return parts
}

func specForTest(t *testing.T, raw []byte) *utls.ClientHelloSpec {
	t.Helper()
	spec, err := (&utls.Fingerprinter{AllowBluntMimicry: true}).RawClientHello(raw)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func curvesForTest(t *testing.T, spec *utls.ClientHelloSpec) []utls.CurveID {
	t.Helper()
	for _, ext := range spec.Extensions {
		if curves, ok := ext.(*utls.SupportedCurvesExtension); ok {
			return curves.Curves
		}
	}
	t.Fatal("supported groups extension is missing")
	return nil
}

func sigAlgsForTest(t *testing.T, spec *utls.ClientHelloSpec) []utls.SignatureScheme {
	t.Helper()
	for _, ext := range spec.Extensions {
		if algs, ok := ext.(*utls.SignatureAlgorithmsExtension); ok {
			return algs.SupportedSignatureAlgorithms
		}
	}
	t.Fatal("signature algorithms extension is missing")
	return nil
}

func normalizeValues(values []uint16) []uint16 {
	out := make([]uint16, len(values))
	for i, value := range values {
		if isGREASE(value) {
			out[i] = 0
		} else {
			out[i] = value
		}
	}
	return out
}

func normalizeCurves(values []utls.CurveID) []uint16 {
	out := make([]uint16, len(values))
	for i, value := range values {
		if isGREASE(uint16(value)) {
			out[i] = 0
		} else {
			out[i] = uint16(value)
		}
	}
	return out
}

func nonGREASEExtensionIDs(ids []uint16) []uint16 {
	out := make([]uint16, 0, len(ids))
	for _, id := range ids {
		if !isGREASE(id) {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func greaseExtensionCount(ids []uint16) int {
	count := 0
	for _, id := range ids {
		if isGREASE(id) {
			count++
		}
	}
	return count
}

func isGREASE(value uint16) bool {
	return value&0x0f0f == 0x0a0a
}

func sniForTest(t *testing.T, parts helloParts) string {
	t.Helper()
	data := parts.extensions[0]
	if len(data) != 1 || len(data[0]) < 5 {
		t.Fatalf("SNI extension is missing or malformed")
	}
	n := int(binary.BigEndian.Uint16(data[0][3:5]))
	if data[0][2] != 0 || 5+n > len(data[0]) {
		t.Fatalf("SNI extension is malformed")
	}
	return string(data[0][5 : 5+n])
}

func alpnForTest(t *testing.T, parts helloParts) []string {
	t.Helper()
	data := parts.extensions[16]
	if len(data) != 1 || len(data[0]) < 2 {
		t.Fatalf("ALPN extension is missing or malformed")
	}
	list := data[0][2:]
	var protos []string
	for len(list) > 0 {
		if int(list[0])+1 > len(list) {
			t.Fatalf("ALPN extension is malformed")
		}
		protos = append(protos, string(list[1:1+int(list[0])]))
		list = list[1+int(list[0]):]
	}
	return protos
}

func testCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.test"},
		DNSNames:     []string{"example.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
