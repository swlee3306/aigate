// Package remote runs gate checks on a separate test VM over ssh. The VM and
// everything it sends back are untrusted: replies are framed, size-capped and
// validated here, and a bad reply is an infrastructure error, never a verdict.
package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aigate/internal/gate"
)

// Config describes the test VM. RepoDir must be an absolute path of the bare
// repository on the VM; WorkDir (default /tmp) holds per-check temp dirs.
type Config struct {
	Host, User, KeyPath, RepoDir string
	// KnownHosts is the known_hosts file the host key is checked against.
	KnownHosts string
	WorkDir    string
	// ConnectTimeout bounds the ssh handshake (default 10s). Grace is added to
	// the check timeouts for the whole ssh call (default 60s).
	ConnectTimeout, Grace time.Duration
	// DefaultTimeout applies to a check with no timeout of its own (default
	// 10m): the VM never runs a check unbounded.
	DefaultTimeout time.Duration
	// SSHBin overrides the ssh binary; empty means $AIGATE_SSH_BIN, then "ssh".
	SSHBin string
	// JumpHost (user@host, optional) reaches Host through that machine, for a
	// caller that cannot connect directly. It is only ever turned into the
	// hardened ProxyCommand of jumpProxy; there is no other proxy option.
	JumpHost string
	Limits   Limits
}

// SSH implements gate.Executor by running checks on a VM over ssh.
type SSH struct {
	cfg Config
	bin string
}

var (
	hostRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	userRE   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	jumpRE   = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9._-]*)@([A-Za-z0-9][A-Za-z0-9._:-]*)$`)
	envRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	junitRef = regexp.MustCompile(`\$\{AIGATE_JUNIT\}|\$AIGATE_JUNIT\b`)
)

// NewSSH validates cfg. It does not connect.
func NewSSH(cfg Config) (*SSH, error) {
	if !hostRE.MatchString(cfg.Host) {
		return nil, fmt.Errorf("remote: invalid host %q", cfg.Host)
	}
	if !userRE.MatchString(cfg.User) {
		return nil, fmt.Errorf("remote: invalid user %q", cfg.User)
	}
	for name, p := range map[string]string{"key": cfg.KeyPath, "known_hosts": cfg.KnownHosts} {
		if p == "" || strings.ContainsAny(p, " \t\n\"'\\%") || strings.HasPrefix(p, "-") {
			return nil, fmt.Errorf("remote: invalid %s path %q", name, p)
		}
	}
	if cfg.JumpHost != "" && !jumpRE.MatchString(cfg.JumpHost) {
		return nil, fmt.Errorf("remote: invalid jump host %q (want user@host)", cfg.JumpHost)
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = "/tmp"
	}
	for name, p := range map[string]string{"RepoDir": cfg.RepoDir, "WorkDir": cfg.WorkDir} {
		if !strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) {
			return nil, fmt.Errorf("remote: %s must be an absolute path, got %q", name, p)
		}
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 60 * time.Second
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = 10 * time.Minute
	}
	cfg.Limits = cfg.Limits.norm()
	bin := cfg.SSHBin
	if bin == "" {
		bin = os.Getenv("AIGATE_SSH_BIN")
	}
	if bin == "" {
		bin = "ssh"
	}
	if cfg.JumpHost != "" && strings.ContainsAny(bin, " \t\n\"'\\%") {
		return nil, fmt.Errorf("remote: ssh binary %q cannot be used in a ProxyCommand", bin)
	}
	return &SSH{cfg: cfg, bin: bin}, nil
}

// jumpProxy is the ProxyCommand reaching the VM through cfg.JumpHost: the same
// ssh binary with the same hardening as the main connection, forwarding stdio
// to the VM with -W. It is built from fixed words and values NewSSH validated
// (no whitespace, quotes or %), so ssh's shell splitting of it is safe.
func (e *SSH) jumpProxy() string {
	secs := int((e.cfg.ConnectTimeout + time.Second - 1) / time.Second)
	m := jumpRE.FindStringSubmatch(e.cfg.JumpHost)
	return strings.Join([]string{e.bin,
		"-F", "/dev/null", "-T",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + e.cfg.KnownHosts,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "UpdateHostKeys=no",
		"-o", "ConnectTimeout=" + strconv.Itoa(secs),
		"-o", "IdentitiesOnly=yes",
		"-o", "IdentityAgent=none",
		"-i", e.cfg.KeyPath,
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no",
		"-o", "LogLevel=ERROR",
		"-l", m[1],
		"-W", "%h:%p",
		m[2],
	}, " ")
}

// sshArgs is every ssh option, ending with the target host.
func (e *SSH) sshArgs() []string { return append(e.sshOpts(), e.cfg.Host) }

// sshOpts is every ssh option except the target host. Host keys are
// always verified against the configured known_hosts file; there is no option
// that relaxes that. Only the configured key is offered; agent, X11 and port
// forwarding are off and ~/.ssh/config is not read.
func (e *SSH) sshOpts() []string {
	secs := int((e.cfg.ConnectTimeout + time.Second - 1) / time.Second)
	var proxy []string
	if e.cfg.JumpHost != "" {
		proxy = []string{"-o", "ProxyCommand=" + e.jumpProxy()}
	}
	return append(proxy,
		"-F", "/dev/null", "-T",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile="+e.cfg.KnownHosts,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "UpdateHostKeys=no",
		"-o", "ConnectTimeout="+strconv.Itoa(secs),
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "IdentitiesOnly=yes",
		"-o", "IdentityAgent=none",
		"-i", e.cfg.KeyPath,
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "LogLevel=ERROR",
		"-l", e.cfg.User,
	)
}

// shq is the only place arguments are escaped for the remote shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// remoteCmd is `bash --noprofile --norc -c <wrapper> aigate-remote <mode> <args...>`, every word
// escaped by shq. No argument is ever spliced into script text.
func remoteCmd(mode string, args []string) (string, error) {
	words := append([]string{"bash", "--noprofile", "--norc", "-c", wrapper, "aigate-remote", mode}, args...)
	for i, w := range words {
		if strings.ContainsRune(w, 0) {
			return "", errors.New("remote: argument contains a NUL byte")
		}
		words[i] = shq(w)
	}
	return strings.Join(words, " "), nil
}

// Prepare sends a git bundle of shas over ssh stdin and unpacks it into the
// bare repository at RepoDir, creating it if needed.
func (e *SSH) Prepare(ctx context.Context, repo string, shas []string) error {
	path, cleanup, err := makeBundle(repo, shas)
	if err != nil {
		return err
	}
	defer cleanup()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd, err := remoteCmd("prep", append([]string{e.cfg.RepoDir}, shas...))
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute+e.cfg.Grace)
	defer cancel()
	out, err := e.call(cctx, cmd, f, 256, 512)
	if err != nil {
		return fmt.Errorf("remote prepare: %w", err)
	}
	if string(out) != "AIGATE-PREP-OK\n" {
		return fmt.Errorf("remote prepare: unexpected reply %q", clip(out))
	}
	return nil
}

// Close has nothing to release: every call is its own ssh process.
func (e *SSH) Close() error { return nil }

// RunCheck runs req.Setup then req.Argv in a fresh worktree of req.SHA on the
// VM and returns what the wrapper framed. Any malformed or over-limit reply is
// an error.
func (e *SSH) RunCheck(ctx context.Context, req gate.CheckRequest) (gate.CheckOutput, error) {
	switch req.Adapter {
	case "junit", "gotest-json", "exit-code":
	default:
		return gate.CheckOutput{}, fmt.Errorf("check %q: unknown adapter %q", req.CheckID, req.Adapter)
	}
	if !shaRE.MatchString(req.SHA) {
		return gate.CheckOutput{}, fmt.Errorf("remote: %q is not a full commit id", req.SHA)
	}
	for _, argv := range [][]string{req.Setup, req.Argv} {
		if len(argv) > 0 && (argv[0] == "" || strings.HasPrefix(argv[0], "-") || strings.Contains(argv[0], "=")) {
			return gate.CheckOutput{}, fmt.Errorf("check %q: unsupported command name %q", req.CheckID, argv[0])
		}
	}
	if len(req.Argv) == 0 {
		return gate.CheckOutput{}, fmt.Errorf("check %q: empty command", req.CheckID)
	}
	var rb [8]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return gate.CheckOutput{}, err
	}
	rid := hex.EncodeToString(rb[:])
	env := append([]string{}, req.Env...)
	argv := req.Argv
	if req.Adapter == "junit" {
		out := e.cfg.WorkDir + "/aigate-" + rid + "/out"
		env = append(env, "AIGATE_JUNIT="+out)
		argv = make([]string, len(req.Argv))
		for i, a := range req.Argv {
			argv[i] = junitRef.ReplaceAllLiteralString(a, out)
		}
	}
	for _, kv := range env {
		if !envRE.MatchString(kv) {
			return gate.CheckOutput{}, fmt.Errorf("check %q: invalid env entry %q", req.CheckID, kv)
		}
	}
	lim := e.cfg.Limits
	resultMax := 0
	switch req.Adapter {
	case "junit":
		resultMax = lim.JUnitBytes
	case "gotest-json":
		resultMax = lim.JSONBytes
	}
	if req.Timeout <= 0 {
		req.Timeout = e.cfg.DefaultTimeout
	}
	n := 1
	if len(req.Setup) > 0 {
		n = 2
	}
	tmo := strconv.FormatFloat(req.Timeout.Seconds(), 'f', 3, 64)
	budget := e.cfg.Grace + time.Duration(n)*req.Timeout
	args := []string{e.cfg.RepoDir, e.cfg.WorkDir, rid, req.SHA, req.Adapter, tmo,
		strconv.Itoa(resultMax), strconv.Itoa(lim.TailBytes),
		strconv.Itoa(len(req.Setup)), strconv.Itoa(len(env)), strconv.Itoa(len(argv))}
	args = append(append(append(args, req.Setup...), env...), argv...)
	cmd, err := remoteCmd("run", args)
	if err != nil {
		return gate.CheckOutput{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	start := time.Now()
	reply, err := e.call(cctx, cmd, nil, lim.maxReply(), 512)
	if err != nil {
		if cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			return gate.CheckOutput{}, fmt.Errorf("remote check %q: no reply within %v", req.CheckID, budget)
		}
		return gate.CheckOutput{}, fmt.Errorf("remote check %q: %w", req.CheckID, err)
	}
	out, err := parseReply(reply, req.Adapter, resultMax, lim.TailBytes)
	if err != nil {
		return gate.CheckOutput{}, fmt.Errorf("remote check %q: %w", req.CheckID, err)
	}
	out.Seconds = time.Since(start).Seconds()
	return out, nil
}

// call runs one ssh command and returns its stdout, at most maxOut bytes: the
// call is cancelled and fails the moment more arrives. Exit 255 (ssh's own
// failure) and any non-zero exit are errors.
func (e *SSH) call(ctx context.Context, remote string, stdin io.Reader, maxOut, maxErr int) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.bin, append(e.sshArgs(), "--", remote)...)
	cmd.Stdin = stdin
	cmd.WaitDelay = 2 * time.Second
	stdout := &capBuf{max: maxOut, cancel: cancel}
	stderr := &capBuf{max: maxErr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if stdout.over {
		return nil, fmt.Errorf("reply exceeds %d bytes", stdout.max)
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ctx.Err() == nil {
			return nil, newExitError(ee.ExitCode(), stderr.b.Bytes())
		}
		return nil, fmt.Errorf("ssh: %w", err)
	}
	return stdout.b.Bytes(), nil
}

// ExitError is a remote command that ended with a non-zero status (or ssh itself failing, status 255). Its text is
// the same as before it became a type; callers that must tell the wrapper's own exit codes apart (docs/63: 2 =
// "command not allowed", 6 = no disk) use errors.As.
type ExitError struct {
	Code   int
	Stderr string // clipped, untrusted
}

func newExitError(code int, stderr []byte) *ExitError {
	return &ExitError{Code: code, Stderr: clip(stderr)}
}

func (e *ExitError) Error() string {
	kind := "remote command failed"
	if e.Code == 255 {
		kind = "ssh connection failed"
	}
	return fmt.Sprintf("%s (exit %d): %s", kind, e.Code, e.Stderr)
}

// capBuf keeps at most max bytes. With a cancel func (stdout) one byte more
// is fatal and cancels the call, so an endless stream never grows memory;
// without one (stderr) the head is kept and the rest dropped.
type capBuf struct {
	b      bytes.Buffer
	max    int
	over   bool
	cancel context.CancelFunc
}

func (c *capBuf) Write(p []byte) (int, error) {
	room := c.max - c.b.Len()
	if len(p) <= room {
		return c.b.Write(p)
	}
	c.b.Write(p[:room])
	if c.cancel == nil {
		return len(p), nil
	}
	c.over = true
	c.cancel()
	return room, errors.New("output over limit")
}

func clip(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// parseReply validates the wrapper's framing:
//
//	AIGATE1\nrc=N\ntimedout=0|1\nsetupfailed=0|1\ntail=N\n<N bytes>\nresult=absent|N\n[<N bytes>\n]END\n
//
// and nothing after END. resultMax is the cap for the adapter's result.
func parseReply(b []byte, adapter string, resultMax, tailMax int) (gate.CheckOutput, error) {
	var out gate.CheckOutput
	bad := func(why string) (gate.CheckOutput, error) {
		return gate.CheckOutput{}, fmt.Errorf("malformed reply: %s", why)
	}
	line := func() (string, bool) {
		i := bytes.IndexByte(b, '\n')
		if i < 0 || i > 64 {
			return "", false
		}
		s := string(b[:i])
		b = b[i+1:]
		return s, true
	}
	num := func(name string, lo, hi int) (int, error) {
		s, ok := line()
		v, found := strings.CutPrefix(s, name+"=")
		if !ok || !found {
			return 0, fmt.Errorf("missing %s", name)
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < lo || n > hi || strconv.Itoa(n) != v {
			return 0, fmt.Errorf("bad %s %q", name, v)
		}
		return n, nil
	}
	if s, ok := line(); !ok || s != "AIGATE1" {
		return bad("no header")
	}
	rc, err := num("rc", 0, 255)
	if err != nil {
		return bad(err.Error())
	}
	to, err := num("timedout", 0, 1)
	if err != nil {
		return bad(err.Error())
	}
	sf, err := num("setupfailed", 0, 1)
	if err != nil {
		return bad(err.Error())
	}
	tl, err := num("tail", 0, tailMax)
	if err != nil {
		return bad(err.Error())
	}
	if len(b) < tl+1 || b[tl] != '\n' {
		return bad("short tail")
	}
	out.RC, out.TimedOut, out.SetupFailed, out.Tail = rc, to == 1, sf == 1, string(b[:tl])
	b = b[tl+1:]
	rs, ok := line()
	rv, found := strings.CutPrefix(rs, "result=")
	if !ok || !found {
		return bad("missing result")
	}
	var res []byte
	if rv != "absent" {
		n, err := strconv.Atoi(rv)
		if err != nil || n < 0 || strconv.Itoa(n) != rv {
			return bad("bad result length " + rv)
		}
		if n > resultMax {
			return gate.CheckOutput{}, fmt.Errorf("check output exceeds %d bytes", resultMax)
		}
		if len(b) < n+1 || b[n] != '\n' {
			return bad("short result")
		}
		res = append([]byte{}, b[:n]...)
		b = b[n+1:]
	}
	if s, ok := line(); !ok || s != "END" || len(b) != 0 {
		return bad("bad trailer")
	}
	if res != nil {
		if adapter == "exit-code" || out.TimedOut || out.SetupFailed || out.RC == 127 {
			return bad("result present for a run that cannot have one")
		}
		if adapter == "junit" {
			out.JUnit = res
		} else {
			out.GoTestJSON = res
		}
	}
	return out, nil
}

// wrapper is the one fixed script run on the VM (bash: it needs job control to
// kill whole process groups, and arrays). Arguments arrive only as positional
// parameters. prep: stdin is a bundle, unpacked into the bare repo $2; the
// commits $3.. must then exist. run: check out $5 of bare repo $2 into a temp
// dir under $3, run setup then the command with output bounded to the last
// $9 bytes, a hard timeout that kills the process group, and the result file
// read through head -c limit+1; reply with the frame parseReply checks.
// stage-build (docs/63): see StageBuild in stage.go.
const wrapper = `set -m
mode=$1
case $mode in
prep)
	repo=$2
	shift 2
	umask 077
	[ -d "$repo" ] || git init --bare -q "$repo" >&2 || exit 3
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/aigate-prep.XXXXXX") || exit 3
	trap 'rm -rf "$tmp"' EXIT
	cat > "$tmp/b" || exit 3
	git -C "$repo" fetch -q --no-tags "$tmp/b" 'refs/aigate/*:refs/aigate/*' >&2 || exit 4
	for s in "$@"; do git -C "$repo" cat-file -e "$s^{commit}" || exit 5; done
	echo AIGATE-PREP-OK
	exit 0
	;;
stage-build)
	# docs/63: build the npm cache of the lockfile at commit $5 (already in the bare repo $2) in a CLEAN temp dir under $3
	# and reply with the frame StageBuild parses. Failures are framed (exit 0); only infrastructure problems exit non-zero.
	repo=$2 work=$3 rid=$4 sha=$5 smax=$6 stmo=$7
	[[ $sha =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || exit 2
	[[ $rid =~ ^[0-9a-f]{16}$ ]] || exit 2
	[[ $smax =~ ^[0-9]{1,10}$ ]] && [[ $stmo =~ ^[0-9]{1,5}$ ]] || exit 2
	# the caller may tighten the limits (tests do), never loosen them
	STAGE_MAX=1073741824
	STAGE_TIMEOUT=600
	[ "$smax" -ge 1 ] && [ "$smax" -lt "$STAGE_MAX" ] && STAGE_MAX=$smax
	[ "$stmo" -ge 1 ] && [ "$stmo" -lt "$STAGE_TIMEOUT" ] && STAGE_TIMEOUT=$stmo
	umask 077
	mkdir -p "$work" && d="$work/aigate-stage-$rid" && mkdir "$d" || exit 3
	trap 'cd /; rm -rf "$d"' EXIT
	sfail() { printf 'AIGATE-STAGE1-FAIL\ncode=%s\n' "$1"; exit 0; }
	stage_detect_js='const fs=require("fs");try{const d=process.argv[1];const pj=JSON.parse(fs.readFileSync(d+"/package.json","utf8"));const lk=JSON.parse(fs.readFileSync(d+"/package-lock.json","utf8"));const pre="https://registry.npmjs.org/";let bad=!pj||typeof pj!=="object"||pj.workspaces!==undefined||(lk.lockfileVersion!==2&&lk.lockfileVersion!==3)||!lk.packages||typeof lk.packages!=="object";const odd=v=>typeof v==="string"&&/^(file:|git\+|git:|github:|link:)/.test(v);const off=v=>v!==undefined&&!(typeof v==="string"&&v.startsWith(pre));if(!bad){for(const [k,e] of Object.entries(lk.packages)){if(!e||typeof e!=="object"){bad=true;break}if(e.link===true||odd(e.version)||odd(e.resolved)){bad=true}if(k!==""&&off(e.resolved)){bad=true}if(k===""&&e.workspaces!==undefined){bad=true}}}const walk=o=>{for(const e of Object.values(o||{})){if(odd(e.version)||odd(e.resolved)||off(e.resolved)){bad=true}if(e.dependencies){walk(e.dependencies)}}};if(!bad){walk(lk.dependencies)}process.exit(bad?10:0)}catch(e){process.exit(10)}'
	mkdir "$d/in" || exit 3
	git --git-dir="$repo" cat-file -e "$sha^{commit}" 2>/dev/null || exit 5   # not in the repo: an infrastructure error, not no_lockfile
	git --git-dir="$repo" show "$sha:package.json" > "$d/in/package.json" 2>/dev/null || sfail no_lockfile
	git --git-dir="$repo" show "$sha:package-lock.json" > "$d/in/package-lock.json" 2>/dev/null || sfail no_lockfile
	command -v node >/dev/null 2>&1 || sfail build_failed
	node -e "$stage_detect_js" "$d/in" >/dev/null 2>&1 || sfail unsupported
	if command -v sha256sum >/dev/null 2>&1; then lock=$(sha256sum < "$d/in/package-lock.json")
	else lock=$(shasum -a 256 < "$d/in/package-lock.json"); fi
	lock=${lock%% *}
	[[ $lock =~ ^[0-9a-f]{64}$ ]] || sfail build_failed
	: > "$d/in/user.empty" && : > "$d/in/global.empty" || exit 3
	( cd "$d/in" && exec npm ci --ignore-scripts --no-audit --no-fund --os=linux --cpu=x64 --libc=glibc \
		--userconfig "$d/in/user.empty" --globalconfig "$d/in/global.empty" \
		--registry https://registry.npmjs.org/ --cache "$d/cache" ) > "$d/npm.out" 2>&1 < /dev/null &
	pid=$!
	( sleep "$STAGE_TIMEOUT"; : > "$d/to"; kill -s KILL -- "-$pid" ) >/dev/null 2>&1 < /dev/null &
	wd=$!
	wait "$pid"; rc=$?
	kill -s KILL -- "-$wd" >/dev/null 2>&1
	kill -s KILL -- "-$pid" >/dev/null 2>&1
	if [ "$rc" -ne 0 ] || [ -e "$d/to" ] || [ ! -d "$d/in/node_modules" ]; then sfail build_failed; fi
	[ -d "$d/cache" ] || sfail build_failed
	tar -cf - -C "$d/cache" . 2>/dev/null | head -c "$((STAGE_MAX + 1))" > "$d/out.tar"
	trc=${PIPESTATUS[0]}
	size=$(wc -c < "$d/out.tar" | tr -d ' ')
	[ "$size" -gt "$STAGE_MAX" ] && sfail too_large
	{ [ "$trc" -ne 0 ] || [ "$size" -eq 0 ]; } && sfail build_failed
	printf 'AIGATE-STAGE1\nlock=%s\nsize=%s\n' "$lock" "$size"
	cat "$d/out.tar"
	exit 0
	;;
run) ;;
*) exit 2 ;;
esac
repo=$2 work=$3 rid=$4 sha=$5 adapter=$6 tmo=$7 lim=$8 tailmax=$9
ns=${10} ne=${11} na=${12}
shift 12
setup=("${@:1:$ns}")
envv=("${@:$((ns+1)):$ne}")
argv=("${@:$((ns+ne+1)):$na}")
umask 077
mkdir -p "$work" && d="$work/aigate-$rid" && mkdir "$d" || exit 3
cleanup() {
	cd /
	git -C "$repo" worktree remove --force "$d/wt" >/dev/null 2>&1
	git -C "$repo" worktree prune >/dev/null 2>&1
	rm -rf "$d"
}
trap cleanup EXIT
git -C "$repo" -c core.hooksPath=/dev/null worktree add -q --detach "$d/wt" "$sha" >/dev/null || exit 6
cd "$d/wt" || exit 6
exec 2>/dev/null
phase() {
	local kind=$1 r2= wd= g=
	shift
	rm -f "$d/ot" "$d/so" "$d/to" "$d/tail"
	mkfifo "$d/ot" || exit 3
	tail -c "$tailmax" < "$d/ot" > "$d/tail" &
	local r1=$!
	if [ "$kind" = json ]; then
		mkfifo "$d/so" || exit 3
		( tee "$d/ot" < "$d/so" | head -c "$((lim+1))" > "$d/out" ) >/dev/null 2>&1 &
		r2=$!
		env "$@" < /dev/null > "$d/so" 2> "$d/ot" &
	else
		env "$@" < /dev/null > "$d/ot" 2>&1 &
	fi
	local pid=$!
	if [ "$tmo" != 0 ]; then
		( sleep "$tmo"; : > "$d/to"; kill -s KILL "$pid"; kill -s KILL -- "-$pid" ) >/dev/null 2>&1 < /dev/null &
		wd=$!
	fi
	wait "$pid"
	prc=$?
	[ -n "$wd" ] && kill -s KILL -- "-$wd" >/dev/null 2>&1
	kill -s KILL "$pid" >/dev/null 2>&1
	kill -s KILL -- "-$pid" >/dev/null 2>&1
	( sleep 5; kill -s KILL -- "-$r1" ${r2:+"-$r2"} ) >/dev/null 2>&1 < /dev/null &
	g=$!
	wait "$r1"
	[ -n "$r2" ] && wait "$r2"
	kill -s KILL -- "-$g" >/dev/null 2>&1
	pto=0
	if [ -f "$d/to" ] && [ "$prc" -eq 137 ]; then
		pto=1
		prc=124
	fi
	: >> "$d/tail"
}
emit() {
	printf 'AIGATE1\nrc=%s\ntimedout=%s\nsetupfailed=%s\n' "$1" "$2" "$3"
	printf 'tail=%s\n' "$(wc -c < "$d/tail" | tr -d ' ')"
	cat "$d/tail"
	printf '\n'
	if [ "$4" = present ]; then
		printf 'result=%s\n' "$(wc -c < "$d/res" | tr -d ' ')"
		cat "$d/res"
		printf '\n'
	else
		printf 'result=absent\n'
	fi
	printf 'END\n'
}
if [ "$ns" -gt 0 ]; then
	phase plain "${setup[@]}"
	if [ "$pto" = 1 ] || [ "$prc" -ne 0 ]; then
		emit "$prc" "$pto" 1 absent
		exit 0
	fi
fi
kind=plain
[ "$adapter" = gotest-json ] && kind=json
rm -f "$d/out"
phase "$kind" "${envv[@]}" "${argv[@]}"
have=absent
if [ "$pto" != 1 ] && [ "$prc" -ne 127 ] && { [ "$adapter" = junit ] || [ "$adapter" = gotest-json ]; } && [ -f "$d/out" ] && [ ! -L "$d/out" ]; then
	head -c "$((lim+1))" < "$d/out" > "$d/res" && have=present
fi
emit "$prc" "$pto" 0 "$have"
exit 0
`
