package broker

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestClientPRStateSendsOnlyRepoAndPR(t *testing.T) {
	var got string
	c := &Client{Socket: serve(t, func(conn net.Conn, line string) {
		got = line
		conn.Write([]byte("{\"ok\":true,\"result\":{\"state\":\"merged\"}}\n"))
	})}
	st, oe := c.PRState(context.Background(), "/r/p", 41)
	if oe != nil || st != PRMerged {
		t.Fatalf("PRState = %q, %v", st, oe)
	}
	if !strings.Contains(got, `"op":"pr_state"`) || !strings.Contains(got, `"pr":41`) || !strings.Contains(got, `"repo":"/r/p"`) {
		t.Fatalf("request = %s", got)
	}
}

func TestClientPRStateRefusesUnknownStateWord(t *testing.T) {
	c := &Client{Socket: serve(t, func(conn net.Conn, _ string) {
		conn.Write([]byte("{\"ok\":true,\"result\":{\"state\":\"draft\"}}\n"))
	})}
	if st, oe := c.PRState(context.Background(), "/r/p", 41); oe == nil || st != "" {
		t.Fatalf("unknown word accepted: %q %v", st, oe)
	}
}

func TestClientPRStateKeepsBrokerCode(t *testing.T) {
	c := &Client{Socket: serve(t, func(conn net.Conn, _ string) {
		conn.Write([]byte("{\"ok\":false,\"code\":\"not_found\"}\n"))
	})}
	if _, oe := c.PRState(context.Background(), "/r/p", 41); oe == nil || oe.Code != "not_found" {
		t.Fatalf("code = %+v", oe)
	}
}
