package testfix

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

type SOCKS5Options struct {
	LogPath     string
	RequireAuth string
	Resolve     map[string]string
}

type socks5Proxy struct {
	logPath     string
	requireAuth string
	resolve     map[string]string
	logMu       sync.Mutex
}

func SOCKS5Proxy(t *testing.T, opts SOCKS5Options) *Server {
	t.Helper()
	res := make(map[string]string, len(opts.Resolve))
	for k, v := range opts.Resolve {
		res[strings.ToLower(k)] = v
	}
	sp := &socks5Proxy{
		logPath:     opts.LogPath,
		requireAuth: opts.RequireAuth,
		resolve:     res,
	}
	return listenRaw(t, sp.handle)
}

func (sp *socks5Proxy) log(kind, atyp, target string) {
	if sp.logPath == "" {
		return
	}
	b, err := pyjson.MarshalLine(pyjson.Obj{
		{Key: "kind", Value: kind},
		{Key: "atyp", Value: atyp},
		{Key: "target", Value: target},
	})
	if err != nil {
		return
	}
	sp.logMu.Lock()
	defer sp.logMu.Unlock()
	f, err := os.OpenFile(sp.logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(b)
	_ = f.Close()
}

func (sp *socks5Proxy) handle(c net.Conn) {
	var head [2]byte
	if _, err := io.ReadFull(c, head[:]); err != nil || head[0] != 0x05 {
		return
	}
	methods := make([]byte, head[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if sp.requireAuth != "" {
		if !slices.Contains(methods, 0x02) {
			sp.log("reject", "", "no_acceptable_method")
			_, _ = c.Write([]byte{0x05, 0xFF})
			return
		}
		if _, err := c.Write([]byte{0x05, 0x02}); err != nil {
			return
		}
		if !sp.authenticate(c) {
			return
		}
	} else {
		if !slices.Contains(methods, 0x00) {
			sp.log("reject", "", "no_acceptable_method")
			_, _ = c.Write([]byte{0x05, 0xFF})
			return
		}
		if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
			return
		}
	}

	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil || req[0] != 0x05 {
		return
	}
	if req[1] != 0x01 {
		_, _ = c.Write(socks5Reply(0x07))
		return
	}
	atyp, host, ok := readSOCKS5Addr(c, req[3])
	if !ok {
		_, _ = c.Write(socks5Reply(0x08))
		return
	}
	var portBuf [2]byte
	if _, err := io.ReadFull(c, portBuf[:]); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(portBuf[:]))
	target := net.JoinHostPort(host, strconv.Itoa(port))

	dialHost := host
	if mapped, found := sp.resolve[strings.ToLower(host)]; found {
		dialHost = mapped
	}
	origin, err := net.Dial("tcp", net.JoinHostPort(dialHost, strconv.Itoa(port)))
	if err != nil {
		sp.log("fail", atyp, target)
		_, _ = c.Write(socks5Reply(0x05))
		return
	}
	sp.log("connect", atyp, target)
	if _, err := c.Write(socks5Reply(0x00)); err != nil {
		_ = origin.Close()
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		spliceHalfClose(c, origin)
	}()
	go func() {
		defer wg.Done()
		spliceHalfClose(origin, c)
	}()
	wg.Wait()
	_ = origin.Close()
}

func (sp *socks5Proxy) authenticate(c net.Conn) bool {
	var verLen [2]byte
	if _, err := io.ReadFull(c, verLen[:]); err != nil || verLen[0] != 0x01 {
		return false
	}
	user := make([]byte, verLen[1])
	if _, err := io.ReadFull(c, user); err != nil {
		return false
	}
	var plen [1]byte
	if _, err := io.ReadFull(c, plen[:]); err != nil {
		return false
	}
	pass := make([]byte, plen[0])
	if _, err := io.ReadFull(c, pass); err != nil {
		return false
	}
	if string(user)+":"+string(pass) != sp.requireAuth {
		sp.log("reject", "", "bad_credentials")
		_, _ = c.Write([]byte{0x01, 0x01})
		return false
	}
	_, err := c.Write([]byte{0x01, 0x00})
	return err == nil
}

func readSOCKS5Addr(r io.Reader, atyp byte) (string, string, bool) {
	switch atyp {
	case 0x01:
		var b [4]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", "", false
		}
		return "ipv4", net.IP(b[:]).String(), true
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			return "", "", false
		}
		b := make([]byte, l[0])
		if _, err := io.ReadFull(r, b); err != nil {
			return "", "", false
		}
		return "fqdn", string(b), true
	case 0x04:
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", "", false
		}
		return "ipv6", net.IP(b[:]).String(), true
	default:
		return "", "", false
	}
}

func socks5Reply(code byte) []byte {
	return []byte{0x05, code, 0x00, 0x01, 127, 0, 0, 1, 0, 0}
}

func spliceHalfClose(src io.Reader, dst net.Conn) {
	_, _ = io.Copy(dst, src)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = dst.Close()
	}
}
