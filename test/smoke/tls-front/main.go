package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 5 {
		return fmt.Errorf("usage: tls-front <port> <backend> <cert> <key> <ready-marker>")
	}
	key, err := tls.LoadX509KeyPair(args[2], args[3])
	if err != nil {
		return fmt.Errorf("read certificate: %w", err)
	}
	backend, err := net.ResolveTCPAddr("tcp4", args[1])
	if err != nil {
		return fmt.Errorf("resolve backend: %w", err)
	}
	config := &tls.Config{
		Certificates: []tls.Certificate{key},
		MinVersion:   tls.VersionTLS12,
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", args[0]))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer listener.Close()
	// The kernel chooses the port when called with zero. Publish it only
	// after the listener exists so clients cannot race startup.
	if err := os.WriteFile(args[4], []byte(listener.Addr().String()), 0o600); err != nil {
		return fmt.Errorf("write ready marker: %w", err)
	}
	for {
		client, acceptErr := listener.Accept()
		if acceptErr != nil {
			return fmt.Errorf("accept: %w", acceptErr)
		}
		go forward(tls.Server(client, config), backend)
	}
}

func forward(client *tls.Conn, backend *net.TCPAddr) {
	defer client.Close()
	server, err := net.DialTCP("tcp4", nil, backend)
	if err != nil {
		return
	}
	defer server.Close()
	finished := make(chan struct{})
	go func() {
		if _, err := io.Copy(server, client); err != nil {
			_ = server.Close()
		} else {
			_ = server.CloseWrite()
		}
		close(finished)
	}()
	if _, err := io.Copy(client, server); err != nil {
		_ = client.Close()
	} else {
		_ = client.CloseWrite()
	}
	<-finished
}
