package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
)

// The adapter identity comes exclusively from its token. Tokens shared by two
// configured identities would make ownership depend on map iteration order.
func readAdapterTokens(specs []string, flag string, seen map[string]bool) (map[string]string, error) {
	tokens := map[string]string{}
	for _, spec := range specs {
		id, path, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(id) == "" || path == "" {
			return nil, fmt.Errorf("expected --%s id=token_file", flag)
		}
		if _, dup := tokens[id]; dup {
			return nil, fmt.Errorf("duplicate adapter ID %q", id)
		}
		token, err := readAdapterToken(path)
		if err != nil {
			return nil, err
		}
		if seen[token] {
			return nil, errors.New("each adapter and recorder requires a distinct token")
		}
		seen[token] = true
		tokens[id] = token
	}
	return tokens, nil
}
func readAdapterToken(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("adapter token must be a private regular file (0600)")
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" || len(data) > 4096 || strings.ContainsAny(token, " \t\n\r") {
		return "", errors.New("invalid adapter token file")
	}
	return token, nil
}
func openChannelListeners(socket, address string) ([]net.Listener, func(), error) {
	var listeners []net.Listener
	var cleanup []func()
	closeAll := func() {
		for _, f := range cleanup {
			f()
		}
	}
	if address != "" {
		host, port, err := net.SplitHostPort(address)
		if err != nil || !loopbackHost(host) {
			return nil, nil, errors.New("--channel-listen requires a loopback host and port")
		}
		if strings.EqualFold(host, "localhost") {
			host = "127.0.0.1"
		}
		l, err := net.Listen("tcp", net.JoinHostPort(host, port))
		if err != nil {
			return nil, nil, err
		}
		listeners = append(listeners, l)
		cleanup = append(cleanup, func() { l.Close() })
	}
	if socket != "" {
		l, closeSocket, err := listen("", 0, socket)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		listeners = append(listeners, l)
		cleanup = append(cleanup, closeSocket)
	}
	return listeners, closeAll, nil
}
