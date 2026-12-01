package server

import (
	"context"
	"net"
	"net/http"
	"os"
)

type approvalProxyKey struct{}

// ApprovalProxyContext checks the UID of a Unix-socket HTTP peer. Terrace's
// own UID can run agent tools and cannot vouch for a direct user decision.
func ApprovalProxyContext(ctx context.Context, conn net.Conn) context.Context {
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return ctx
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return ctx
	}
	var trusted bool
	if err := raw.Control(func(fd uintptr) {
		uid, ok := unixPeerUID(int(fd))
		trusted = ok && uid != uint32(os.Geteuid())
	}); err != nil || !trusted {
		return ctx
	}
	return context.WithValue(ctx, approvalProxyKey{}, true)
}

func (s security) trustedApprovalProxy(r *http.Request) bool {
	if unixRequest(r) {
		trusted, _ := r.Context().Value(approvalProxyKey{}).(bool)
		return trusted
	}
	// An implicit loopback fallback is suitable for local requests but
	// cannot establish provenance for approval mutations.
	return len(s.proxies) > 0 && s.trustedProxy(r)
}
