package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/weaveplatform/artifactweave/test/peertls"
)

func fixtureCertificate(work string) error {
	cert, public, err := peertls.Certificate()
	if err != nil {
		return err
	}
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		return err
	}
	if err = peertls.WritePublic(filepath.Join(work, "peer.pem"), public); err != nil {
		return err
	}
	return writeExclusive(filepath.Join(work, "peer.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
}

func ownedSocket(ctx context.Context, pid int, conn net.Conn) (bool, error) {
	local, peer := conn.LocalAddr().(*net.TCPAddr), conn.RemoteAddr().(*net.TCPAddr)
	switch runtime.GOOS {
	case "darwin":
		output, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-p", strconv.Itoa(pid), "-iTCP", "-sTCP:ESTABLISHED", "-Fpn").Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		rows := strings.Split(string(output), "\n")
		return slices.Contains(rows, "p"+strconv.Itoa(pid)) && slices.Contains(rows, "n"+peer.String()+"->"+local.String()), nil
	case "linux":
		dir := filepath.Join("/proc", strconv.Itoa(pid))
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			return false, err
		}
		owned := map[string]bool{}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return false, err
			}
			owned[target] = true
		}
		table, err := os.Open(filepath.Join(dir, "net", "tcp"))
		if err != nil {
			return false, err
		}
		defer table.Close()
		addr := func(a *net.TCPAddr) string {
			ip := slices.Clone(a.IP.To4())
			slices.Reverse(ip)
			return fmt.Sprintf("%s:%04X", strings.ToUpper(hex.EncodeToString(ip)), a.Port)
		}
		near, far := addr(peer), addr(local)
		rows := bufio.NewScanner(table)
		for rows.Scan() {
			fields := strings.Fields(rows.Text())
			if len(fields) > 9 && fields[1] == near && fields[2] == far && fields[3] == "01" && owned["socket:["+fields[9]+"]"] {
				return true, nil
			}
		}
		return false, rows.Err()
	default:
		return false, errors.New("unsupported OS for connection ownership")
	}
}

func verifiedConnection(ctx context.Context, pid int, backend string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", backend)
	if err != nil {
		return nil, err
	}
	for {
		ok, err := ownedSocket(ctx, pid, conn)
		if ok {
			return conn, nil
		}
		if err != nil {
			conn.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			conn.Close()
			return nil, errors.New("backend ownership unproved")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Each request uses one independently proven socket. A proof failure quarantines
// the still-bound HTTPS listener through shutdown, including provider reconnects.
func httpsForward(work, owner, backend, port, marker string) error {
	pid, err := positivePID(owner)
	if err != nil {
		return err
	}
	addr, err := net.ResolveTCPAddr("tcp4", backend)
	if err != nil || addr.IP.String() != "127.0.0.1" || addr.Port <= 0 {
		return errors.New("backend must be an owned IPv4 loopback listener")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(work, "peer.pem"), filepath.Join(work, "peer.key"))
	if err != nil {
		return err
	}
	if _, err := fixtureOrigins([]string{port}); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		return err
	}
	defer listener.Close()
	// Prevent callers from choosing the rewritten authority or forwarding headers.
	public := "https://" + listener.Addr().String()
	target := &url.URL{Scheme: "http", Host: backend}
	var mu sync.Mutex
	var failed error
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if failed != nil {
			return nil, failed
		}
		// Client cancellation while proving the backend must not quarantine a healthy fixture.
		conn, err := verifiedConnection(context.WithoutCancel(ctx), pid, backend)
		if err != nil {
			failed = errors.New("HTTPS fixture backend ownership failed")
			return nil, errors.Join(failed, writeExclusive(marker+".failed", []byte("backend ownership failed\n")))
		}
		return conn, nil
	}}
	proxy := &httputil.ReverseProxy{Transport: transport, Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target)
		p.Out.Host = listener.Addr().String()
		p.SetXForwarded()
		p.Out.Header.Set("X-Forwarded-Host", listener.Addr().String())
		p.Out.Header.Set("X-JFrog-Override-Base-Url", public)
	}}
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err = writeExclusive(marker, []byte(public+"\n")); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { defer close(done); <-ctx.Done(); server.Close() }()
	err = server.Serve(tls.NewListener(listener, server.TLSConfig))
	stop()
	<-done
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	return failed
}

// The private-origin policy is fixed when the fixture starts. Reserve the peer
// ports before launch, then require the selected ports at bind time.
func fixtureOrigins(ports []string) (string, error) {
	origins := make([]string, len(ports))
	for i, port := range ports {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("invalid fixture port")
		}
		origins[i] = "https://127.0.0.1:" + port
	}
	out, err := json.Marshal(origins)
	return string(out), err
}

func fixturePorts(out io.Writer, reserved []string) error {
	used := map[string]bool{}
	for _, p := range reserved {
		used[p] = true
	}
	var ports []string
	for len(ports) < 3 {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
		defer l.Close()
		p := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		if !used[p] {
			ports = append(ports, p)
		}
	}
	_, err := fmt.Fprintln(out, strings.Join(ports, " "))
	return err
}
