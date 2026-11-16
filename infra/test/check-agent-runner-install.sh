#!/usr/bin/env bash
# install.sh dry-run must print the plan, validate the key and never run ssh.
set -u
D=$(cd "$(dirname "$0")" && pwd); INFRA=$(cd "$D/.." && pwd)
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
fails=0
ok()  { echo "  ok   - $1"; }
bad() { echo "  FAIL - $1"; fails=$((fails+1)); }
assert() { if eval "$2"; then ok "$1"; else bad "$1"; fi; }
mkdir "$T/bin"; printf '#!/bin/sh\necho ssh-called >> "%s/ssh.log"\nexit 1\n' "$T" > "$T/bin/ssh"; chmod +x "$T/bin/ssh"
ssh-keygen -q -t ed25519 -N '' -f "$T/k" -C x
ssh-keygen -q -t ed25519 -N '' -f "$T/admin" -C admin
S="$INFRA/agent-runner/install.sh"
PATH="$T/bin:$PATH" sh "$S" "$T/k.pub" > "$T/o" 2>&1; r=$?
assert "dry-run exits 0" "[ $r -eq 0 ]"
assert "dry-run says nothing changed" "grep -q 'dry-run: nothing changed' '$T/o'"
assert "plan shows forced command line with restrictions" "grep -q 'command=\"/usr/local/sbin/agent-runner\",no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty ssh-ed25519' '$T/o'"
assert "no ssh was started" "[ ! -e '$T/ssh.log' ]"
assert "private key rejected" "! sh '$S' '$T/k' >/dev/null 2>&1"
assert "admin key rejected" "! AIGATE_ADMIN_KEY='$T/admin' sh '$S' '$T/admin.pub' >/dev/null 2>&1"
assert "private key never printed" "! grep -q 'PRIVATE' '$T/o'"
assert "extra args rejected" "! sh '$S' '$T/k.pub' '$T/k.pub' >/dev/null 2>&1"
# docs/39: the review command's CLI arguments come only from the conf: no tools / read-only sandbox
C="$INFRA/agent-runner/agent-runner.conf.example"; W="$INFRA/agent-runner/agent-runner"
assert "wrapper is valid bash" "bash -n '$W'"
assert "conf: claude review has all tools off in print mode" "grep -q '^CLAUDE_REVIEW_ARGS=(-p --tools \"\" ' '$C'"
assert "conf: codex review uses the read-only sandbox" "grep -q '^CODEX_REVIEW_ARGS=(exec .*--sandbox read-only .* -)$' '$C'"
assert "conf: no review arg grants write or bypass" "! grep -E '^(CLAUDE|CODEX)_REVIEW_ARGS=.*(workspace-write|danger|bypass|allowedTools|acceptEdits)' '$C'"
assert "conf example parses and sets the review settings" "bash -c '. \"$C\" && [ \"\${#CLAUDE_REVIEW_ARGS[@]}\" -eq 7 ] && [ -z \"\${CLAUDE_REVIEW_ARGS[2]}\" ] && [ \"\$REVIEW_TIMEOUT\" = 180 ]'"
assert "wrapper and conf defaults agree" "[ \"\$(grep '^CLAUDE_REVIEW_ARGS=' '$W')\" = \"\$(grep '^CLAUDE_REVIEW_ARGS=' '$C')\" ] && [ \"\$(grep '^CODEX_REVIEW_ARGS=' '$W')\" = \"\$(grep '^CODEX_REVIEW_ARGS=' '$C')\" ]"
assert "verify step also tries a bad review command" "grep -q \"'review 1 evil'\" '$INFRA/agent-runner/install.sh'"
[ $fails -eq 0 ]
