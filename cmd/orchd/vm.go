package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"aigate/internal/orch/api"
	"aigate/internal/orch/approvals"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/clone"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/publish"
	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
	"aigate/internal/remote"
)

// vmFlags configures the real VM drivers. Only paths of keys and known_hosts
// files are ever held or printed, never key contents.
type vmFlags struct {
	// BrokerSocket is orchd's --broker-socket (set by run): when non-empty every
	// task that becomes done gets a Draft merge request through the broker.
	BrokerSocket                                               string
	AgentHost, AgentUser, AgentKey, AgentKnownHosts, AgentJump string
	TestHost, TestUser, TestKey, TestKnownHosts, TestRepoDir   string
	TestWorkDir, TestJump                                      string
	CloudCmd, TestSnapshot                                     string
	AgentTimeout                                               time.Duration
	RestoreEachJob, AllowPublishWithoutRestore                 bool
	PruneRestoreVolumes                                        bool
	PruneMax                                                   int
	BaseCache                                                  bool
	BaseCacheTTL                                               time.Duration
	// AgentStage is --agent-stage (docs/63): "off" (default) or "auto".
	AgentStage          string
	ReportDir, GateHome string
	// Publishing (all optional; none given = local-only, nothing is pushed).
	// live is the policy in force (nil without --policy); limits come from it.
	live *policy.Live
	// Set by provider() for the /ops view (zero without VM flags).
	restoreRecord                                                              func() (vm.RestoreRecord, bool)
	cloudStatus                                                                func(context.Context) vm.CloudInfo
	baseCacheDir                                                               string
	PublishAllow, GitRemote, GitLabURL, GitLabProject, GitLabTarget, TokenFile string
	GitRemoteFor                                                               stringList
	GitSSHKey, GitSSHKnownHosts                                                string
	// resolver turns the registry (through the broker) and the pinned
	// known_hosts file into publish remotes for projects the static
	// --git-remote-for list does not name. nil unless remoteResolver built it.
	resolver *clone.Resolver
}

// remoteResolver builds the registry-backed publish remote resolver once. It
// exists only when everything it needs is configured: the broker socket (the
// registry), the default remote (the publisher needs one), the deploy key and
// the pinning file. Otherwise nil: the publisher then has its static remotes
// only. No new flag: the existing --git-ssh-key and --git-ssh-known-hosts are
// the same files the clone endpoint uses.
func (v *vmFlags) remoteResolver() *clone.Resolver {
	if v.resolver == nil && v.BrokerSocket != "" && v.GitRemote != "" && v.GitSSHKey != "" && v.GitSSHKnownHosts != "" {
		// GitHub projects have their own keys next to the shared one
		// (<dir of --git-ssh-key>/keys/<project id>/id_ed25519): no new flag.
		v.resolver = &clone.Resolver{Client: &broker.Client{Socket: v.BrokerSocket}, KnownHosts: v.GitSSHKnownHosts,
			KeysDir: filepath.Join(filepath.Dir(v.GitSSHKey), "keys"), SharedKey: v.GitSSHKey}
	}
	return v.resolver
}

// staticRemoteRepos are the repository paths of the --git-remote-for entries
// (paths only): a static remote beats the registry, so attach_remote refuses
// those projects.
func (v *vmFlags) staticRemoteRepos() []string {
	var out []string
	for _, kv := range v.GitRemoteFor {
		if repo, _, ok := strings.Cut(kv, "="); ok && repo != "" {
			out = append(out, repo)
		}
	}
	return out
}

func (v *vmFlags) register(fs *flag.FlagSet) {
	s := func(p *string, name, def, usage string) {
		fs.StringVar(p, name, envOr("ORCHD_"+strings.ToUpper(strings.ReplaceAll(name, "-", "_")), def), usage)
	}
	// Publishing settings come from flags only: an environment variable in the
	// service unit must not silently widen what orchd may publish.
	sf := func(p *string, name, def, usage string) { fs.StringVar(p, name, def, usage) }
	s(&v.AgentHost, "agent-host", "", "agent VM host (enables the real steps)")
	s(&v.AgentUser, "agent-user", "", "agent VM ssh user (default: the driver's \"agent\")")
	s(&v.AgentKey, "agent-key", "", "path of the agent VM's forced-command ssh key")
	s(&v.AgentKnownHosts, "agent-known-hosts", "", "known_hosts file pinning the agent VM")
	s(&v.AgentJump, "agent-jump", "", "optional user@host jump host for the agent VM")
	s(&v.TestHost, "test-host", "", "test VM host")
	s(&v.TestUser, "test-user", "", "test VM ssh user")
	s(&v.TestKey, "test-key", "", "path of the test VM ssh key")
	s(&v.TestKnownHosts, "test-known-hosts", "", "known_hosts file pinning the test VM")
	s(&v.TestRepoDir, "test-repo-dir", "", "absolute repo directory on the test VM")
	s(&v.TestWorkDir, "test-work-dir", "", "absolute work directory on the test VM (default /tmp)")
	s(&v.TestJump, "test-jump", "", "optional user@host jump host for the test VM")
	s(&v.CloudCmd, "cloud-cmd", "", "command prefix for the openstack CLI used by TestVM.Restore, whitespace separated (default: the driver's)")
	s(&v.TestSnapshot, "test-snapshot", "", "Cinder snapshot the test VM is restored from (default <test VM name>-clean)")
	s(&v.ReportDir, "report-dir", "", "directory for verification reports (default <db dir>/reports)")
	s(&v.GateHome, "gate-home", "", "gate home for approvals and ledger (default <db dir>/gate-home)")
	sf(&v.PublishAllow, "publish-allow", "", "comma separated publish actions that may run without a human (push_branch,draft_pr,notify); empty = every action waits for approval")
	sf(&v.GitRemote, "git-remote", "", "where push_branch pushes refs/heads/orch/<task>: absolute path, https URL or ssh://git@host/group/project.git (no credentials in the URL)")
	sf(&v.GitLabURL, "gitlab-url", "", "GitLab base URL for draft merge requests")
	sf(&v.GitLabProject, "gitlab-project", "", "GitLab project id or path")
	sf(&v.GitLabTarget, "gitlab-target", "main", "target branch of the draft merge request")
	fs.Var(&v.GitRemoteFor, "git-remote-for", "REPO=REMOTE: push tasks of the repository REPO (absolute path) to REMOTE instead of --git-remote (repeatable)")
	sf(&v.GitSSHKey, "git-ssh-key", "", "0600 deploy key used for an ssh:// --git-remote")
	sf(&v.GitSSHKnownHosts, "git-ssh-known-hosts", "", "known_hosts file pinning the ssh:// git server")
	sf(&v.TokenFile, "gitlab-token-file", "", "0600 file holding the GitLab write token (never printed)")
	fs.DurationVar(&v.AgentTimeout, "agent-timeout", steps.DefaultAgentTimeout, "limit of one agent run")
	fs.BoolVar(&v.RestoreEachJob, "restore-each-job", true, "restore the test VM before every verification")
	fs.BoolVar(&v.PruneRestoreVolumes, "prune-restore-volumes", false,
		"after a successful restore, delete the volumes earlier restores created (guarded: exact driver name, not the boot volume, not a snapshot origin, no live attachment)")
	fs.IntVar(&v.PruneMax, "prune-max", 5, "most volumes --prune-restore-volumes deletes per restore")
	fs.BoolVar(&v.BaseCache, "base-cache", true,
		"reuse clean base-commit check output from earlier tasks on the same base (key: repo, base SHA, check request, gate build, test VM image)")
	fs.DurationVar(&v.BaseCacheTTL, "base-cache-ttl", 24*time.Hour, "how long a cached base result stays valid")
	fs.StringVar(&v.AgentStage, "agent-stage", envOr("ORCHD_AGENT_STAGE", steps.StageOff),
		"install the project's npm dependencies into the agent's workspace before the agent runs (docs/63): off or auto; off changes nothing, and the agent VM's agent-runner must be reinstalled before auto is useful")
	fs.BoolVar(&v.AllowPublishWithoutRestore, "allow-publish-without-restore", false,
		"allow --restore-each-job=false together with publishing (a check can then leave a process that forges the next task's results)")
}

// enabled reports whether any VM flag that selects the real drivers is set.
func (v *vmFlags) enabled() bool {
	for _, x := range []string{v.AgentHost, v.AgentUser, v.AgentKey, v.AgentKnownHosts, v.AgentJump,
		v.TestHost, v.TestUser, v.TestKey, v.TestKnownHosts, v.TestRepoDir, v.TestWorkDir, v.TestJump, v.CloudCmd} {
		if x != "" {
			return true
		}
	}
	return false
}

// agentStageMode is the effective --agent-stage value.
func (v *vmFlags) agentStageMode() string {
	if v.AgentStage == "" {
		return steps.StageOff
	}
	return v.AgentStage
}

// validate refuses a half-specified VM configuration.
func (v *vmFlags) validate() error {
	if v.PruneMax < 0 || v.PruneMax > 50 {
		return errors.New("--prune-max must be between 0 (default 5) and 50")
	}
	var missing []string
	for _, r := range []struct{ name, val string }{
		{"agent-host", v.AgentHost}, {"agent-key", v.AgentKey}, {"agent-known-hosts", v.AgentKnownHosts},
		{"test-host", v.TestHost}, {"test-user", v.TestUser}, {"test-key", v.TestKey},
		{"test-known-hosts", v.TestKnownHosts}, {"test-repo-dir", v.TestRepoDir},
	} {
		if r.val == "" {
			missing = append(missing, "--"+r.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("VM flags are only partly specified; missing %s (give all of them or none)", strings.Join(missing, ", "))
	}
	if v.AgentTimeout <= 0 {
		return errors.New("--agent-timeout must be positive")
	}
	return nil
}

// checkAgentStage refuses a --agent-stage value other than off or auto (an empty value is off). It runs
// whether or not the VM flags are given: a typo must not pass silently.
func (v *vmFlags) checkAgentStage() error {
	if v.AgentStage == "" || v.AgentStage == steps.StageOff || v.AgentStage == steps.StageAuto {
		return nil
	}
	return fmt.Errorf("--agent-stage must be %q or %q, got %q", steps.StageOff, steps.StageAuto, v.AgentStage)
}

// publishConfigured reports whether any publishing flag is set.
func (v *vmFlags) publishConfigured() bool {
	for _, x := range []string{v.GitRemote, strings.Join(v.GitRemoteFor, ""), v.GitLabURL, v.TokenFile, v.PublishAllow, v.GitSSHKey, v.GitSSHKnownHosts} {
		if x != "" {
			return true
		}
	}
	return false
}

// gateHome is the gate home orchd and the steps use (and `orch approve` must).
func (v *vmFlags) gateHome(dbPath string) string {
	if v.GateHome != "" {
		return v.GateHome
	}
	return filepath.Join(filepath.Dir(dbPath), "gate-home")
}

// checkLocations refuses a database, gate home or token file that the agent or
// test VM can see (they live outside every allowed repository root) and a
// token file that is not private.
func (v *vmFlags) checkLocations(dbPath string, exposed []string) error {
	for name, p := range map[string]string{"database": dbPath, "gate home": v.gateHome(dbPath), "token file": v.TokenFile} {
		if p == "" {
			continue
		}
		if err := approvals.CheckOutside(p, exposed); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// reportDir is where verification reports are saved: the flag, else
// <db dir>/reports. The step provider and the API's report endpoint share it.
func (v *vmFlags) reportDir(dbPath string) string {
	if v.ReportDir != "" {
		return v.ReportDir
	}
	return filepath.Join(filepath.Dir(dbPath), "reports")
}

// provider builds the real step provider. Nothing connects to a VM here.
func (v *vmFlags) provider(st *store.Store, dbPath string) (api.StepProvider, error) {
	if err := v.validate(); err != nil {
		return nil, err
	}
	reportDir, gateHome := v.reportDir(dbPath), v.gateHome(dbPath)
	agent := &vm.AgentVM{Host: v.AgentHost, User: v.AgentUser, KeyPath: v.AgentKey,
		KnownHosts: v.AgentKnownHosts, JumpHost: v.AgentJump}
	if v.live != nil {
		lim := v.live.Current().Limits
		agent.MaxCommits = lim.MaxCommits
		agent.MaxBytes = lim.MaxFetchBytes
	}
	sshCfg := remote.Config{Host: v.TestHost, User: v.TestUser, KeyPath: v.TestKey,
		KnownHosts: v.TestKnownHosts, RepoDir: v.TestRepoDir, WorkDir: v.TestWorkDir, JumpHost: v.TestJump}
	if _, err := remote.NewSSH(sshCfg); err != nil { // validates host, user, paths early
		return nil, fmt.Errorf("test VM: %w", err)
	}
	cloud := &vm.OpenStackCLI{Prefix: strings.Fields(v.CloudCmd), Probe: sshBannerProbe(v.TestHost), Snapshot: v.TestSnapshot,
		PruneRestoreVolumes: v.PruneRestoreVolumes, MaxPrune: v.PruneMax}
	test := &vm.TestVM{Cloud: cloud, SSH: sshCfg, Snapshot: v.TestSnapshot, PruneRestoreVolumes: v.PruneRestoreVolumes,
		OnPrune: pruneLogger(os.Stderr)}
	cfg := steps.DefaultConfig()
	cfg.Agent, cfg.Test = agent, test
	cfg.AgentTimeout, cfg.RestoreEachJob = v.AgentTimeout, v.RestoreEachJob
	cfg.AgentStage = v.AgentStage
	cfg.ReportDir, cfg.GateHome = reportDir, gateHome
	cfg.Policy = v.live
	if v.BrokerSocket != "" {
		// docs/37: the PR body facts come from the task's report (ReportDir)
		// and a read-only `git diff --numstat` (git from the fixed tool dirs).
		bmr := &steps.BrokerMR{Client: &broker.Client{Socket: v.BrokerSocket}, ReportDir: reportDir, Git: clone.FindTool("git")}
		cfg.MR = bmr
		// docs/38: the AI review comment, only when the allowlist also names
		// ai_review (checked at every PR creation). docs/39: the claude and
		// codex reviewers run on the agent VM (`agent-runner review`).
		bmr.Agent = agent
		cfg.Review = bmr
		// docs/43: the base failure diagnosis, only when the allowlist names
		// ai_review (checked at every failed verification).
		cfg.Diagnose = bmr
		// docs/45: `/orch review` PR comments, only when the allowlist also
		// names pr_commands (checked every round; run by main's poller).
		cfg.Commands = bmr
		// docs/46: `/orch revise` (when the allowlist names pr_revise,
		// pr_commands and draft_pr) posts its fixed notices through the
		// broker; the new task itself goes through the API's submit path
		// (api.NewDaemon calls SetSubmitter).
		cfg.Notice = bmr
		// docs/66: the automatic retry of a failed task also needs the project's
		// auto_revise switch (read from the broker's registry, fail-closed).
		cfg.AutoReviseOn = steps.NewAutoReviseSwitch(bmr.Client, steps.DefaultAutoReviseTTL)
		// docs/69: the automatic merge of a gated, reviewed PR needs the project's
		// merge_on_pass switch (same reader, fail-closed); the broker checks it again.
		cfg.AutoMergeOn = steps.NewAutoMergeSwitch(bmr.Client, steps.DefaultAutoReviseTTL)
		// W3d-1: a Draft MR/PR only when draft_pr is allowed: the policy's
		// allowlist (cfg.Policy) or, without a policy file, --publish-allow.
		cfg.MRAllow = policy.NewAllowlist(splitList(v.PublishAllow)...)
	}
	v.restoreRecord = test.LastRestore
	v.cloudStatus = test.CloudStatus
	if v.BaseCache && v.BaseCacheTTL > 0 {
		cfg.BaseCache = &steps.BaseCache{Dir: filepath.Join(gateHome, ".aigate", "base-cache"), TTL: v.BaseCacheTTL, Scope: buildID()}
		v.baseCacheDir = cfg.BaseCache.Dir
	}
	if v.live != nil && !v.publishConfigured() {
		// Nothing is published, but a policy still decides (and a human can
		// only approve what the publisher plans): LocalOnlyPublisher plans nothing.
		cfg.Publisher = steps.LocalOnlyPublisher{}
	}
	if v.publishConfigured() {
		repoRemotes := map[string]string{}
		for _, kv := range v.GitRemoteFor {
			repo, remote, ok := strings.Cut(kv, "=")
			if !ok || repo == "" || remote == "" {
				return nil, fmt.Errorf("--git-remote-for %q must be REPO=REMOTE", kv)
			}
			if _, dup := repoRemotes[repo]; dup {
				return nil, fmt.Errorf("--git-remote-for repeats %s", repo)
			}
			repoRemotes[repo] = remote
		}
		pcfg := publish.Config{Remote: v.GitRemote, RepoRemotes: repoRemotes, TokenFile: v.TokenFile, SSHKeyFile: v.GitSSHKey, SSHKnownHosts: v.GitSSHKnownHosts,
			Allow:  policy.NewAllowlist(splitList(v.PublishAllow)...),
			GitLab: publish.GitLab{BaseURL: v.GitLabURL, Project: v.GitLabProject, TargetBranch: v.GitLabTarget},
			Grants: approvals.Grants{Home: gateHome},
			Ledger: publish.LedgerRecorder(policy.OrchLedgerPath(gateHome))}
		if res := v.remoteResolver(); res != nil {
			pcfg.RemoteResolver = res.Resolve
		}
		if v.live != nil {
			pcfg.AllowSource = func() policy.Allowlist { return v.live.Current().AllowList() }
		}
		pub, err := publish.New(pcfg)
		if err != nil {
			return nil, err
		}
		cfg.Publisher = pub
	}
	p, err := steps.NewProvider(st, cfg)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// pruneLogger returns the TestVM.OnPrune callback that writes one line per
// background prune: counts, then the deleted and skipped volume NAMES (the
// "name id" entries are cut to the name; no ids, no credentials).
func pruneLogger(w io.Writer) func(vm.PruneResult, error) {
	names := func(l []string) string {
		var n []string
		for _, e := range l {
			n = append(n, strings.Fields(e + " ")[0])
		}
		return strings.Join(n, ",")
	}
	return func(res vm.PruneResult, err error) {
		line := fmt.Sprintf("orchd: background prune: deleted %d [%s], skipped %d [%s], warnings %d",
			len(res.Deleted), names(res.Deleted), len(res.Skipped), names(res.Skipped), len(res.Warnings))
		if err != nil {
			line += ", error: " + err.Error()
		}
		fmt.Fprintln(w, line)
	}
}

// sshBannerProbe checks that sshd answers on the ssh port WITH its protocol
// banner. A bare TCP connect is not enough: right after a restore the port can
// accept connections before sshd sends its banner, and the executor's first ssh
// then fails with "Connection timed out during banner exchange" (seen live:
// task 2, three restores in a row). It still does not authenticate and does
// not check host keys: the executor does that on first use.
func sshBannerProbe(host string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		h := host
		if !strings.Contains(h, ":") || strings.Count(h, ":") > 1 {
			h = net.JoinHostPort(h, "22")
		}
		return probeBanner(ctx, h, 5*time.Second, 5*time.Second)
	}
}

// probeBanner dials addr and requires the first line to start with "SSH-".
func probeBanner(ctx context.Context, addr string, dialTimeout, readTimeout time.Duration) error {
	c, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	deadline := time.Now().Add(readTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := c.SetReadDeadline(deadline); err != nil {
		return err
	}
	line, err := bufio.NewReaderSize(io.LimitReader(c, 255), 256).ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("no ssh banner from %s: %w", addr, err)
	}
	if !strings.HasPrefix(line, "SSH-") {
		return fmt.Errorf("%s answers but not with an ssh banner", addr)
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// checkRestoreMode refuses --restore-each-job=false together with any
// publishing configuration (flags, or an allowlist in the policy) unless
// --allow-publish-without-restore is given: without a restore, test code of one
// job can persist into the next verification.
func (v *vmFlags) checkRestoreMode() error {
	if v.RestoreEachJob || v.AllowPublishWithoutRestore {
		return nil
	}
	if v.publishConfigured() || v.live != nil && len(v.live.Current().Allowlist) > 0 {
		return errors.New("--restore-each-job=false with publishing configured (allowlist, git remote or GitLab) is refused; " +
			"restore the test VM per job or pass --allow-publish-without-restore explicitly")
	}
	return nil
}

// describe lists the effective configuration for the startup log. It names
// hosts, remotes and the source of the allowlist, never key files' contents,
// token values or paths of secrets.
func (v *vmFlags) describe(db string, concurrency int) []string {
	allow, source := "none (every action waits for approval)", "none"
	switch {
	case v.live != nil:
		pol := v.live.Current()
		allow, source = strings.Join(pol.Allowlist, ","), "policy file"
		if allow == "" {
			allow = "empty (every action waits for approval)"
		}
	case v.PublishAllow != "":
		allow, source = v.PublishAllow, "--publish-allow flag"
	}
	l := []string{
		"database " + db,
		fmt.Sprintf("concurrency %d, agent timeout %s", concurrency, v.AgentTimeout),
		fmt.Sprintf("restore test VM before each job: %t", v.RestoreEachJob),
		fmt.Sprintf("base result cache: %t (ttl %s)", v.BaseCache, v.BaseCacheTTL),
		"agent dependency staging: " + v.agentStageMode(),
		fmt.Sprintf("prune old restore volumes after a restore: %t (max %d per restore)", v.PruneRestoreVolumes, v.PruneMax),
		"publish allowlist: " + allow + " (source: " + source + ")",
	}
	if v.live != nil {
		l = append(l, "policy hash "+v.live.Current().Hash())
	} else {
		l = append(l, "policy: none")
	}
	if v.GitRemote != "" {
		l = append(l, "git remote (push_branch): "+v.GitRemote)
	}
	for _, kv := range v.GitRemoteFor {
		l = append(l, "git remote override (push_branch): "+kv)
	}
	if v.GitLabURL != "" {
		l = append(l, fmt.Sprintf("GitLab draft MR: %s project %s target %s (token file set: %t)",
			v.GitLabURL, v.GitLabProject, v.GitLabTarget, v.TokenFile != ""))
	}
	if v.AllowPublishWithoutRestore && !v.RestoreEachJob && v.publishConfigured() {
		l = append(l, "WARNING: publishing without a test VM restore per job (--allow-publish-without-restore)")
	}
	if v.enabled() {
		l = append(l, "agent VM "+v.AgentHost+", test VM "+v.TestHost)
	} else {
		l = append(l, "no VM flags: placeholder steps (tasks end failed)")
	}
	return l
}

// buildID identifies this orchd build (VCS revision when stamped): a new gate
// build never reuses cached base results of an older one.
func buildID() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		rev, dirty := "", ""
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				if s.Value == "true" {
					dirty = "+dirty"
				}
			}
		}
		if rev != "" {
			return rev + dirty
		}
	}
	return "unstamped"
}

// startCommandPoller runs the provider's PR command poller (docs/45) in the
// background when it has one; the returned function stops it and waits.
func startCommandPoller(ctx context.Context, p api.StepProvider) func() {
	cp, ok := p.(interface{ RunCommandPoller(context.Context) })
	if !ok {
		return func() {}
	}
	pctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); cp.RunCommandPoller(pctx) }()
	return func() { cancel(); <-done }
}
