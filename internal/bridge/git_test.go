package bridge

import (
	"bufio"
	"fmt"
	"strings"
	"testing"
)

func TestBridgeBindAndPushBoundaries(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:9443": true, "[::1]:9443": true, "100.99.0.1:9443": true, "[fd7a:115c:a1e0::1]:443": true, "0.0.0.0:80": false, "192.0.2.1:90": false, "localhost:80": false} {
		if validAddress(addr) != want {
			t.Fatal(addr)
		}
	}
	ref := "refs/terrace/runners/brg_1/thr_2/msg_3"
	zero, sha := strings.Repeat("0", 40), strings.Repeat("a", 40)
	for _, tc := range []struct {
		old, new, ref, flush string
		valid                bool
	}{
		{zero, sha, ref, "0000", true}, {zero, sha, ref, "0040", false}, {zero, sha, "refs/heads/main", "0000", false}, {zero, sha, ref + "/other", "0000", false}, {sha, sha, ref, "0000", false}, {zero, zero, ref, "0000", false},
	} {
		line := tc.old + " " + tc.new + " " + tc.ref + "\x00report-status"
		body := fmt.Sprintf("%04x%s%s", len(line)+4, line, tc.flush)
		if (checkPush(bufio.NewReader(strings.NewReader(body)), ref) == nil) != tc.valid {
			t.Fatalf("unexpected accept for %+v", tc)
		}
	}
}
