// Package broker is orchd's only way to the AI plan service and GitLab: a
// client of the orch-broker unix socket (protocol D1: one newline-terminated
// JSON request, one JSON reply, one connection per call). orchd holds no key
// and opens no other connection for these jobs.
package broker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"time"
)

// Limits of the wire.
const (
	// MaxRequestBytes is the broker's request cap (D1); bigger is refused
	// here, before connecting.
	MaxRequestBytes = 512 * 1024
	// MaxReplyBytes bounds what a reply may be (a plan with usage is far
	// smaller); more is treated as an unavailable broker.
	MaxReplyBytes = 1 << 20
	dialTimeout   = 2 * time.Second
)

// Codes the client itself produces (never the broker's text).
const (
	CodeUnavailable = "broker_unavailable"
	CodeTooLarge    = "too_large"
)

// Default whole-call limits: the broker's own processing limit (D1) plus a
// margin for connecting and writing.
var defaultTimeouts = map[string]time.Duration{
	"status":      8 * time.Second,
	"refine":      65 * time.Second,
	"plan":        75 * time.Second, // docs/72: the broker's 70 s plus a margin
	"create_mr":   25 * time.Second,
	"review_mr":   88 * time.Second, // docs/38: the broker's 85 s plus a margin
	"post_review": 33 * time.Second, // docs/39: the broker's 30 s plus a margin
	"merge_pr":    43 * time.Second, // docs/69: the broker's 40 s plus a margin
	"pr_state":    23 * time.Second, // docs/75: the broker's 20 s plus a margin
	// docs/43: the broker's 70 s plus a margin.
	"diagnose_base": 73 * time.Second,
	// docs/45: the broker's 30 s plus a margin.
	"list_commands": 33 * time.Second,
	// docs/46: the broker's 30 s plus a margin.
	"post_notice": 33 * time.Second,
	// docs/47: the broker's 10 s plus a margin.
	"authorize_repair": 13 * time.Second,
}

// OpError is a failed call. Code is the broker's registered code (a short
// lowercase word, validated here) or one of the client's own. Nothing else
// from the broker's reply is kept: its message text is never read.
type OpError struct {
	Code string
	// Unsent is true when the failure happened before the request line was
	// completely written (no broker, dial failure, request refused locally).
	// Only then is it certain the broker did no work for this call; after a
	// complete write the broker may have spent money even if nothing came back.
	Unsent bool
	// TimedOut is true when the call's own time limit ended it while the
	// request was already (completely or partly) written: no answer came in
	// time. A broker `timeout` reply is Code "timeout" instead.
	TimedOut bool
	// Partial is set only for a create_partial or link_partial reply whose detail passed
	// validation (see PartialDetail); nothing else of a reply is kept.
	Partial *PartialDetail
}

func (e *OpError) Error() string { return "broker: " + e.Code }

// Client talks to one broker socket. An empty Socket (feature off) answers
// broker_unavailable without connecting.
type Client struct {
	Socket string
	// Timeout, when positive, replaces the per-op default (tests).
	Timeout time.Duration
}

var codeRe = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

type request struct {
	V    int    `json:"v"`
	Op   string `json:"op"`
	Args any    `json:"args"`
}

type reply struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Code   string          `json:"code"`
	// Detail is read for create_partial only (see parsePartialDetail).
	Detail json.RawMessage `json:"detail"`
}

// Encode is the request line without its newline. HTML escaping is off: <, >
// and & stay one byte (Go would expand each to six), so what is measured
// against MaxRequestBytes is what the broker reads.
func Encode(op string, args any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(request{V: 1, Op: op, Args: args}); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func unavailable() *OpError { return &OpError{Code: CodeUnavailable} }

// unsent is unavailable() for a failure before the request was fully written.
func unsent(code string) *OpError { return &OpError{Code: code, Unsent: true} }

// ValidSocketPath reports whether p may be configured: absolute and clean.
func ValidSocketPath(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

// Do sends one request and returns the result object of an ok reply. Every
// failure is an *OpError with a fixed code; no transport or broker text
// escapes. The call is bounded by ctx and the op's time limit.
func (c *Client) Do(ctx context.Context, op string, args any) (json.RawMessage, *OpError) {
	if c == nil || c.Socket == "" || !ValidSocketPath(c.Socket) {
		return nil, unsent(CodeUnavailable)
	}
	body, err := Encode(op, args)
	if err != nil {
		return nil, unsent("bad_request")
	}
	if len(body) > MaxRequestBytes {
		return nil, unsent(CodeTooLarge)
	}
	d := c.Timeout
	if d <= 0 {
		d = defaultTimeouts[op]
	}
	if d <= 0 {
		d = 25 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	dctx, dcancel := context.WithTimeout(ctx, dialTimeout)
	defer dcancel()
	conn, err := (&net.Dialer{}).DialContext(dctx, "unix", c.Socket)
	if err != nil {
		return nil, unsent(CodeUnavailable)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	// Closing the connection when ctx ends unblocks a stuck read or write.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	// Best effort: the encoded request (a token value rides in set_token) is
	// overwritten once written. The encoder's pooled state and the kernel's
	// socket buffers are copies this code cannot reach (documented limit).
	wire := append(body, '\n')
	_, err = conn.Write(wire)
	clear(wire)
	clear(body)
	if err != nil {
		return nil, unsent(CodeUnavailable)
	}
	line, err := readLine(conn)
	if err != nil {
		e := unavailable()
		// The connection deadline equals the context's, so the read can fail a
		// hair before the context reports its own end: both count.
		var ne net.Error
		e.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
		return nil, e
	}
	var r reply
	dec := json.NewDecoder(bytes.NewReader(line))
	if err := dec.Decode(&r); err != nil {
		return nil, unavailable()
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, unavailable()
	}
	if !r.OK {
		if !codeRe.MatchString(r.Code) {
			return nil, unavailable()
		}
		e := &OpError{Code: r.Code}
		if r.Code == CodeCreatePartial || r.Code == CodeLinkPartial {
			e.Partial = parsePartialDetail(r.Detail)
		}
		return nil, e
	}
	if len(r.Result) == 0 || r.Result[0] != '{' {
		return nil, unavailable()
	}
	return r.Result, nil
}

func readLine(r io.Reader) ([]byte, error) {
	br := bufio.NewReaderSize(io.LimitReader(r, MaxReplyBytes+1), 32*1024)
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > MaxReplyBytes {
			return nil, errors.New("reply too large")
		}
		switch {
		case err == nil:
			return bytes.TrimRight(buf, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return nil, err
		}
	}
}
