// See ADR-0040.
package display

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand/v2"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

const (
	ScreenWidth  = 1440
	ScreenHeight = 900
)

//go:embed all:novnc
var novnc embed.FS

var siteHandler = func() http.Handler {
	sub, err := fs.Sub(novnc, "novnc")
	if err != nil {
		panic(err)
	}
	return http.FileServerFS(sub)
}()

const (
	x11Unix      = "/tmp/.X11-unix"
	displayMin   = 42
	displaySpan  = 58
	displayTries = 8
	startTimeout = 10 * time.Second
	stopTimeout  = 5 * time.Second
	probeTimeout = 500 * time.Millisecond
	rfbTarget    = "127.0.0.1"
	xvncHint     = "odda needs TigerVNC's Xvnc for its per-browser virtual displays; " +
		"on Debian/Ubuntu: apt install tigervnc-standalone-server"
)

func init() {
	for ext, typ := range map[string]string{
		".ico":  "image/x-icon",
		".ttf":  "font/ttf",
		".woff": "font/woff",
		".mp3":  "audio/mpeg",
		".oga":  "audio/ogg",
	} {
		_ = mime.AddExtensionType(ext, typ)
	}
}

type xvncProc struct {
	cmd     *exec.Cmd
	errFile *os.File
	done    chan struct{}
}

type VirtualDisplay struct {
	xvnc     *xvncProc
	display  string
	rfbPort  int
	httpPort int
	bind     string
	bindHost string
	srv      *http.Server
	srvErr   string
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	pipes    map[*websocket.Conn]struct{}
	closed   bool
}

func (v *VirtualDisplay) Display() string { return v.display }

func (v *VirtualDisplay) RFBPort() int { return v.rfbPort }

func (v *VirtualDisplay) HTTPPort() int { return v.httpPort }

func (v *VirtualDisplay) VNCURL() string {
	return fmt.Sprintf("vnc://%s:%d", rfbTarget, v.rfbPort)
}

func (v *VirtualDisplay) NoVNCURL() string {
	return fmt.Sprintf("http://%s:%d/vnc.html", v.bindHost, v.httpPort)
}

func (v *VirtualDisplay) Env() map[string]string {
	return map[string]string{"DISPLAY": v.display}
}

func (v *VirtualDisplay) Close() error {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return nil
	}
	v.closed = true
	pipes := make([]*websocket.Conn, 0, len(v.pipes))
	for c := range v.pipes {
		pipes = append(pipes, c)
	}
	v.mu.Unlock()
	v.cancel()
	for _, c := range pipes {
		_ = c.Close(websocket.StatusGoingAway, "")
	}
	if v.srv != nil {
		_ = v.srv.Close()
	}
	if p := v.xvnc; p != nil {
		if !waitDone(p.done, 0) {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
			if !waitDone(p.done, stopTimeout) {
				_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
				waitDone(p.done, stopTimeout)
			}
		}
		_ = p.errFile.Close()
	}
	return nil
}

func waitDone(done <-chan struct{}, d time.Duration) bool {
	if d > 0 {
		select {
		case <-done:
			return true
		case <-time.After(d):
			return false
		}
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func bindHost(bind string) string {
	if bind != "0.0.0.0" && bind != "::" {
		return bind
	}
	c, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		return bind
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

func tcpReady(host string, port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), probeTimeout)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func rfbBannerOK(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(rfbTarget, strconv.Itoa(port)), probeTimeout)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(probeTimeout))
	buf := make([]byte, 12)
	n, err := c.Read(buf)
	if n == 0 && err != nil {
		return false
	}
	return strings.HasPrefix(string(buf[:n]), "RFB ")
}

func xSocketReady(displayNum int) bool {
	c, err := net.DialTimeout("unix", filepath.Join(x11Unix, fmt.Sprintf("X%d", displayNum)), probeTimeout)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func freePort() (int, error) {
	c, err := net.Listen("tcp", net.JoinHostPort(rfbTarget, "0"))
	if err != nil {
		return 0, err
	}
	port := c.Addr().(*net.TCPAddr).Port
	return port, c.Close()
}

func ProcessAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func reapStaleDisplay(displayNum int) bool {
	lock := fmt.Sprintf("/tmp/.X%d-lock", displayNum)
	xSocket := filepath.Join(x11Unix, fmt.Sprintf("X%d", displayNum))
	data, err := os.ReadFile(lock)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			_, err := os.Stat(xSocket)
			return errors.Is(err, fs.ErrNotExist)
		}
		return false
	}
	owner, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || ProcessAlive(owner) {
		return false
	}
	_ = os.Remove(lock)
	_ = os.Remove(xSocket)
	return true
}

func stderrTail(f *os.File) string {
	if f == nil {
		return ""
	}
	data, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<20))
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(strings.ToValidUTF8(string(data), "\ufffd"))
	runes := []rune(s)
	if len(runes) > 400 {
		runes = runes[len(runes)-400:]
	}
	return string(runes)
}

func spawnXvnc(displayNum, rfbPort, width, height int) (*xvncProc, error) {
	xvnc, err := exec.LookPath("Xvnc")
	if err != nil {
		return nil, errors.New(xvncHint)
	}
	if err := os.MkdirAll(x11Unix, 0o755); err != nil {
		return nil, err
	}
	errFile, err := os.CreateTemp("", "odda-xvnc-*.log")
	if err != nil {
		return nil, err
	}
	_ = os.Remove(errFile.Name())
	cmd := exec.Command(xvnc,
		fmt.Sprintf(":%d", displayNum),
		"-geometry", fmt.Sprintf("%dx%d", width, height),
		"-depth", "24",
		"-rfbport", strconv.Itoa(rfbPort),
		"-localhost",
		"-SecurityTypes", "None",
		"-ac",
		"-extension", "RANDR",
	)
	cmd.Stderr = errFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGTERM}
	if err := cmd.Start(); err != nil {
		_ = errFile.Close()
		return nil, err
	}
	p := &xvncProc{cmd: cmd, errFile: errFile, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (v *VirtualDisplay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		v.pipe(w, r)
		return
	}
	siteHandler.ServeHTTP(w, r)
}

func (v *VirtualDisplay) pipe(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		_ = c.Close(websocket.StatusGoingAway, "")
		return
	}
	v.pipes[c] = struct{}{}
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		delete(v.pipes, c)
		v.mu.Unlock()
		_ = c.Close(websocket.StatusNormalClosure, "")
	}()
	rfb, err := net.DialTimeout("tcp", net.JoinHostPort(rfbTarget, strconv.Itoa(v.rfbPort)), startTimeout)
	if err != nil {
		log.Printf("display %s: Failed to connect to %s:%d: %v", v.display, rfbTarget, v.rfbPort, err)
		_ = c.Close(websocket.StatusInternalError, "Failed to connect to downstream server")
		return
	}
	defer rfb.Close()
	if tc, ok := rfb.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	nc := websocket.NetConn(v.ctx, c, websocket.MessageBinary)
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(rfb, nc)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(nc, rfb)
		done <- struct{}{}
	}()
	<-done
	rfb.Close()
	nc.Close()
	<-done
}

type attempt struct {
	v        *VirtualDisplay
	xvncTail string
	srvTail  string
	fatal    error
}

func startAttempt(displayNum int, bind, host string, width, height int) attempt {
	rfbPort, err := freePort()
	if err != nil {
		return attempt{srvTail: err.Error()}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bind, "0"))
	if err != nil {
		return attempt{srvTail: err.Error()}
	}
	httpPort := ln.Addr().(*net.TCPAddr).Port
	p, err := spawnXvnc(displayNum, rfbPort, width, height)
	if err != nil {
		ln.Close()
		if err.Error() == xvncHint {
			return attempt{fatal: err}
		}
		return attempt{xvncTail: err.Error()}
	}
	ctx, cancel := context.WithCancel(context.Background())
	v := &VirtualDisplay{
		xvnc: p, display: fmt.Sprintf(":%d", displayNum), rfbPort: rfbPort, httpPort: httpPort,
		bind: bind, bindHost: host, ctx: ctx, cancel: cancel, pipes: map[*websocket.Conn]struct{}{},
	}
	v.srv = &http.Server{Handler: v}
	go func() {
		if err := v.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			v.srvErr = err.Error()
		}
	}()
	deadline := time.Now().Add(startTimeout)
	for time.Now().Before(deadline) && !waitDone(p.done, 0) {
		if xSocketReady(displayNum) && rfbBannerOK(rfbPort) && tcpReady(host, httpPort) {
			return attempt{v: v}
		}
		time.Sleep(50 * time.Millisecond)
	}
	tail := stderrTail(p.errFile)
	srvTail := v.srvErr
	_ = v.Close()
	return attempt{xvncTail: tail, srvTail: srvTail}
}

func New(bind string, width, height int) (*VirtualDisplay, error) {
	host := bindHost(bind)
	order := rand.Perm(displaySpan)
	var xvncTail, srvTail string
	for i := range displayTries {
		displayNum := displayMin + order[i]
		if !reapStaleDisplay(displayNum) {
			continue
		}
		a := startAttempt(displayNum, bind, host, width, height)
		if a.fatal != nil {
			return nil, a.fatal
		}
		if a.v != nil {
			return a.v, nil
		}
		xvncTail, srvTail = a.xvncTail, a.srvTail
	}
	tail := xvncTail
	if tail == "" {
		tail = srvTail
	}
	detail := " (no free display number)"
	if tail != "" {
		detail = ": " + tail
	}
	return nil, errors.New("virtual display failed to start" + detail)
}
