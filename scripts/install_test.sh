#!/usr/bin/env bash
# Tests for the PATH handling in scripts/install.sh. No network and no real
# HOME: each case sources the installer in a clean bash, under a throwaway HOME,
# with the login shell and the OS faked, and calls one function.
#
#   bash scripts/install_test.sh
set -euo pipefail

installer="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/install.sh"
tmp="$(mktemp -d)"
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
failures=0

fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }

expect_eq() { [ "$1" = "$2" ] || fail "$3: got '$1', want '$2'"; }

expect_has() {
  case "$1" in *"$2"*) ;; *) fail "$3: output does not contain '$2'"$'\n'"$1" ;; esac
}

# run <home> <login shell> <Linux|Darwin> <code>: source the installer and eval
# <code> with nothing inherited but a minimal PATH.
run() {
  mkdir -p "$1"
  env -i HOME="$1" SHELL="$2" FAKE_OS="$3" PATH=/usr/bin:/bin \
    bash -c 'source "$1"; uname() { echo "$FAKE_OS"; }; eval "$2"' _ "$installer" "$4" 2>&1
}

# --- shell_profile: the file a new terminal of each shell reads -------------
expect_eq "$(run "$tmp/p1" /bin/zsh Linux shell_profile)" "$tmp/p1/.zshrc" "zsh"
expect_eq "$(run "$tmp/p2" /bin/zsh Darwin 'ZDOTDIR=$HOME/zdot shell_profile')" "$tmp/p2/zdot/.zshrc" "zsh with ZDOTDIR"
mkdir -p "$tmp/p3"; touch "$tmp/p3/.bash_profile"
expect_eq "$(run "$tmp/p3" /bin/bash Linux shell_profile)" "$tmp/p3/.bashrc" "bash on Linux, even with a .bash_profile"
mkdir -p "$tmp/p4"; touch "$tmp/p4/.bashrc"
expect_eq "$(run "$tmp/p4" /bin/bash Darwin shell_profile)" "$tmp/p4/.bash_profile" "bash on macOS, even with a .bashrc"
expect_eq "$(run "$tmp/p5" /usr/bin/fish Linux shell_profile)" "$tmp/p5/.config/fish/config.fish" "fish"
expect_eq "$(run "$tmp/p6" /usr/bin/fish Linux 'XDG_CONFIG_HOME=$HOME/xdg shell_profile')" "$tmp/p6/xdg/fish/config.fish" "fish with XDG_CONFIG_HOME"
expect_eq "$(run "$tmp/p7" /bin/tcsh Linux shell_profile)" "$tmp/p7/.profile" "any other shell"

# --- check_path on the default directory ------------------------------------
# The exact lines the installer writes, unexpanded on purpose.
sh_line='export PATH="$HOME/.local/bin":"$PATH"'
fish_line='fish_add_path "$HOME/.local/bin"'

h="$tmp/zsh"; mkdir -p "$h"
# A comment that merely mentions the directory must not count as the line:
# the old `grep -qF "$dir"` stopped here and wrote nothing.
printf '# tools end up in %s/.local/bin\n' "$h" > "$h/.zshrc"
out="$(run "$h" /bin/zsh Darwin 'check_path "$HOME/.local/bin"')" || fail "zsh: check_path failed"
expect_eq "$(grep -cxF "$sh_line" "$h/.zshrc")" 1 "zsh: the export is appended despite a comment naming the dir"
expect_has "$out" "open a new terminal" "zsh: says what to do next"
out="$(run "$h" /bin/zsh Darwin 'check_path "$HOME/.local/bin"')" || fail "zsh rerun: check_path failed"
expect_eq "$(grep -cxF "$sh_line" "$h/.zshrc")" 1 "zsh rerun: still exactly one export"
expect_has "$out" "already adds" "zsh rerun: says the profile is fine"

# A home path full of shell metacharacters. The written line has to work, not
# only be there: a fresh bash that sources the profile finds nan in it.
h="$tmp/bash \$USER \`x\` 'q\""
run "$h" /bin/bash Linux 'check_path "$HOME/.local/bin"' >/dev/null || fail "bash: check_path failed"
expect_eq "$(grep -cxF "$sh_line" "$h/.bashrc")" 1 "bash: the export line"
mkdir -p "$h/.local/bin"; printf '#!/bin/sh\necho fake-nan\n' > "$h/.local/bin/nan"; chmod +x "$h/.local/bin/nan"
expect_eq "$(env -i HOME="$h" PATH=/usr/bin:/bin bash -c 'source "$HOME/.bashrc"; command -v nan')" "$h/.local/bin/nan" "bash: the written line puts nan on PATH"

h="$tmp/fish"
run "$h" /usr/bin/fish Linux 'check_path "$HOME/.local/bin"' >/dev/null || fail "fish: check_path failed"
expect_eq "$(grep -cxF "$fish_line" "$h/.config/fish/config.fish")" 1 "fish: fish syntax, not an export"

h="$tmp/inpath"
run "$h" /bin/zsh Linux 'PATH="$HOME/.local/bin:$PATH" check_path "$HOME/.local/bin"' >/dev/null || fail "in PATH: check_path failed"
[ ! -e "$h/.zshrc" ] || fail "in PATH: a profile was written anyway"

# A custom dir: no file is touched, and the printed line, run as printed, puts
# the literal directory first - metacharacters and all.
h="$tmp/custom"
custom="$h/odd \$HOME \`x\` it's"
out="$(run "$h" /bin/zsh Linux "check_path $(printf '%q' "$custom")")" || fail "custom dir: check_path failed"
[ -z "$(ls -A "$h")" ] || fail "custom dir: a file was written in HOME: $(ls -A "$h")"
line="$(printf '%s\n' "$out" | sed -n 's/^    //p')"
expect_eq "$(env -i PATH=/usr/bin:/bin bash -c "$line"'; printf %s "${PATH%%:*}"')" "$custom" "custom dir: the printed line is literal"

h="$tmp/customfish"
out="$(run "$h" /usr/bin/fish Linux 'check_path "$HOME/elsewhere"')" || fail "custom fish: check_path failed"
[ -z "$(ls -A "$h")" ] || fail "custom fish: a file was written in HOME"
expect_has "$out" "    fish_add_path '$h/elsewhere'" "custom fish: prints fish syntax"

# macOS bash: the profile a Terminal.app login shell reads.
h="$tmp/macbash"
run "$h" /bin/bash Darwin 'check_path "$HOME/.local/bin"' >/dev/null || fail "macOS bash: check_path failed"
expect_eq "$(grep -cxF "$sh_line" "$h/.bash_profile")" 1 "macOS bash: written to .bash_profile"
[ ! -e "$h/.bashrc" ] || fail "macOS bash: .bashrc written"

# A shell that does not read ~/.profile: the file is still written, but no
# success is claimed and the line is handed over.
h="$tmp/tcsh"
out="$(run "$h" /bin/tcsh Linux 'check_path "$HOME/.local/bin"')" || fail "tcsh: check_path failed"
expect_eq "$(grep -cxF "$sh_line" "$h/.profile")" 1 "tcsh: ~/.profile is still written"
expect_has "$out" "if your shell doesn't read ~/.profile, add this line yourself: $sh_line" "tcsh: hands over the line"
case "$out" in *"added "*) fail "tcsh: claimed success" ;; esac

# Root with no INSTALL_DIR: machine-wide default. Fake id on PATH.
fakebin="$tmp/fakebin"; mkdir -p "$fakebin"
printf '#!/bin/sh\n[ "$1" = -u ] && echo "${FAKE_UID:-1000}" || echo tester\n' > "$fakebin/id"
printf '#!/bin/sh\nexit 1\n' > "$fakebin/sudo"
chmod +x "$fakebin/id" "$fakebin/sudo"
dir_for() { env -i HOME="$tmp/roothome" FAKE_UID="$1" PATH="$fakebin:/usr/bin:/bin" $2 bash -c 'source "$1"; printf %s "$INSTALL_DIR"' _ "$installer"; }
expect_eq "$(dir_for 0 '')" /usr/local/bin "root: defaults to /usr/local/bin"
expect_eq "$(dir_for 0 INSTALL_DIR=/opt/x)" /opt/x "root: an explicit INSTALL_DIR wins"
expect_eq "$(dir_for 1000 '')" "$tmp/roothome/.local/bin" "user: defaults to ~/.local/bin"

# --- warn_if_shadowed --------------------------------------------------------
h="$tmp/shadow"; mkdir -p "$h/old" "$h/.local/bin"
expect_eq "$(run "$h" /bin/zsh Linux 'warn_if_shadowed "" "$HOME/.local/bin"')" "" "shadow: nothing found, nothing said"
expect_eq "$(run "$h" /bin/zsh Linux 'warn_if_shadowed "$HOME/.local/bin/nan" "$HOME/.local/bin"')" "" "shadow: the same dir is not another nan"
ln -s "$h/.local/bin" "$h/link"
expect_eq "$(run "$h" /bin/zsh Linux 'warn_if_shadowed "$HOME/link/nan" "$HOME/.local/bin"')" "" "shadow: a symlink to the same dir is not another nan"
out="$(run "$h" /bin/zsh Linux 'warn_if_shadowed "$HOME/old/nan" "$HOME/.local/bin"')"
expect_has "$out" "$h/old/nan" "shadow: names the old binary"
expect_has "$out" "remove it: rm '$h/old/nan'" "shadow: plain rm for a writable dir"

# Permission cases mean nothing as root, which can write anywhere.
if [ "$(id -u)" != 0 ]; then
  h="$tmp/ro"; mkdir -p "$h/old"; chmod 555 "$h/old"
  out="$(run "$h" /bin/zsh Linux 'warn_if_shadowed "$HOME/old/nan" "$HOME/.local/bin"')"
  expect_has "$out" "remove it: sudo rm '$h/old/nan'" "shadow: sudo rm for a root-owned dir"

  # A root-owned ~/.local gets a chown hint before the sudo fallback.
  h="$tmp/rootowned"; mkdir -p "$h/.local"; chmod 555 "$h/.local"
  out="$(env -i HOME="$h" SHELL=/bin/zsh PATH="$fakebin:/usr/bin:/bin" bash -c 'source "$1"; install_bin /bin/ls "$HOME/.local/bin"' _ "$installer" 2>&1)" || true
  expect_has "$out" "sudo chown -R \"\$(id -un)\" '$h/.local'" "unwritable ~/.local: chown hint"

  h="$tmp/locked"; mkdir -p "$h"; touch "$h/.zshrc"; chmod 444 "$h/.zshrc"
  out="$(run "$h" /bin/zsh Linux 'check_path "$HOME/.local/bin"')" || fail "unwritable profile: the installer aborted"
  expect_has "$out" "add this line to it yourself" "unwritable profile: says so"
  expect_has "$out" "$sh_line" "unwritable profile: prints the line"
fi

# --- report_install ----------------------------------------------------------
# A fake curl, defined after the installer is sourced, writes down each call
# and the body it was given. Nothing leaves the machine.
fake_curl='curl() {
  echo call >> "$HOME/calls"
  while [ $# -gt 0 ]; do
    case "$1" in --data) printf %s "$2" > "$HOME/body"; shift ;; http*) printf %s "$1" > "$HOME/url" ;; esac
    shift
  done
}'
uuid_re='^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'

# A first install: one request, the four fields and nothing else, and the new
# id kept where the CLI reads it.
h="$tmp/report"
out="$(run "$h" /bin/zsh Darwin "$fake_curl"'; report_install v0.2.1 darwin arm64')" || fail "report: report_install failed"
expect_eq "$out" "" "report: prints nothing"
expect_eq "$(wc -l < "$h/calls" | tr -d ' ')" 1 "report: one request"
id="$(cat "$h/.config/nan/install_id")"
[[ $id =~ $uuid_re ]] || fail "report: install_id '$id' is not a lowercase v4 UUID"
expect_eq "$(cat "$h/body")" "{\"install_id\":\"$id\",\"app_version\":\"0.2.1\",\"os\":\"macos\",\"arch\":\"arm64\"}" "report: only the four fields"
expect_eq "$(cat "$h/url")" "https://cloud-api.nan.builders/api/cli/install" "report: the install endpoint"
expect_eq "$(ls -ld "$h/.config/nan" | cut -c1-10)" "drwx------" "report: the config dir is the member's only"
expect_eq "$(ls -l "$h/.config/nan/install_id" | cut -c1-10)" "-rw-------" "report: install_id is the member's only"

# A reinstall or an update reuses the id: it is not a new install.
rm -f "$h/calls"
run "$h" /bin/zsh Linux "$fake_curl"'; report_install v0.2.2 linux amd64' >/dev/null || fail "reinstall: report_install failed"
expect_eq "$(cat "$h/.config/nan/install_id")" "$id" "reinstall: the id is kept"
expect_eq "$(cat "$h/body")" "{\"install_id\":\"$id\",\"app_version\":\"0.2.2\",\"os\":\"linux\",\"arch\":\"amd64\"}" "reinstall: same id, new version"

# An id the CLI wrote (no trailing newline) is reused too; garbage is replaced.
h="$tmp/report-cli"; mkdir -p "$h/.config/nan"
printf '0f8fad5b-d9cb-469f-a165-70867728950e' > "$h/.config/nan/install_id"
run "$h" /bin/zsh Linux "$fake_curl"'; report_install v0.2.1 linux amd64' >/dev/null
expect_has "$(cat "$h/body")" '"install_id":"0f8fad5b-d9cb-469f-a165-70867728950e"' "cli id: reused"
h="$tmp/report-bad"; mkdir -p "$h/.config/nan"
printf '/home/someone\n' > "$h/.config/nan/install_id"
run "$h" /bin/zsh Linux "$fake_curl"'; report_install v0.2.1 linux amd64' >/dev/null
[[ $(cat "$h/.config/nan/install_id") =~ $uuid_re ]] || fail "bad id: not replaced"
case "$(cat "$h/body")" in *someone*) fail "bad id: sent" ;; esac

# Something other than a regular file at the id's path (a FIFO nobody writes
# to, a link to /dev/zero) must not hang the install: it is replaced by a new
# id. A watchdog kills the run after five seconds so a regression fails here
# instead of hanging the suite.
for kind in fifo zero; do
  h="$tmp/report-$kind"; mkdir -p "$h/.config/nan"
  if [ "$kind" = fifo ]; then mkfifo "$h/.config/nan/install_id"; else ln -s /dev/zero "$h/.config/nan/install_id"; fi
  run "$h" /bin/zsh Linux "$fake_curl"'; report_install v0.2.1 linux amd64' >/dev/null &
  run_pid=$!
  for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$run_pid" 2>/dev/null || break; sleep 0.5; done
  if kill -0 "$run_pid" 2>/dev/null; then
    pkill -P "$run_pid" 2>/dev/null || true; kill "$run_pid" 2>/dev/null || true
    fail "$kind at the id path: the install hung"
  fi
  wait "$run_pid" 2>/dev/null || true
  [ -f "$h/.config/nan/install_id" ] && [[ $(head -c 64 "$h/.config/nan/install_id") =~ $uuid_re ]] || fail "$kind at the id path: not replaced by a new id"
done

# A link to a directory at the id's path is replaced by the new id, not
# written through into the directory it points to.
h="$tmp/report-linkdir"; mkdir -p "$h/.config/nan" "$h/elsewhere"
ln -s "$h/elsewhere" "$h/.config/nan/install_id"
run "$h" /bin/zsh Linux "$fake_curl"'; report_install v0.2.1 linux amd64' >/dev/null || fail "link to a directory: report_install failed"
[ ! -L "$h/.config/nan/install_id" ] && [ -f "$h/.config/nan/install_id" ] || fail "link to a directory: the link was not replaced"
[ -z "$(ls -A "$h/elsewhere")" ] || fail "link to a directory: wrote into its target: $(ls -A "$h/elsewhere")"
[ -e "$h/calls" ] || fail "link to a directory: no request was sent"

# The id is written only into a HOME the running user owns. Root with its
# own HOME (a container, `sudo -H`) creates and sends one like anyone.
as_root='id() { if [ "${1:-}" = -u ]; then echo 0; else command id "$@"; fi; }'
h="$tmp/report-root"
out="$(run "$h" /bin/zsh Linux "$fake_curl; $as_root"'; report_install v0.2.1 linux amd64')" || fail "root: report_install failed"
expect_eq "$out" "" "root: prints nothing"
id="$(cat "$h/.config/nan/install_id")"
[[ $id =~ $uuid_re ]] || fail "root with its own HOME: no id created"
expect_has "$(cat "$h/body")" "\"install_id\":\"$id\"" "root with its own HOME: the id is sent"

# Under `sudo` $HOME can still be the member's, and a root-owned
# ~/.config/nan there would lock the CLI out of its own directory: nothing
# is written, and an id that is not kept is not sent, so two such installs
# never count twice.
expect_eq "$(run "$tmp/mine" /bin/zsh Linux 'home_is_mine && echo yes')" yes "home_is_mine: a HOME the user owns"
if [ "$(id -u)" != 0 ]; then
  expect_eq "$(HOME=/ bash -c 'source "$1"; home_is_mine || echo no' _ "$installer")" no "home_is_mine: a HOME someone else owns"
fi
foreign_home='home_is_mine() { return 1; }'
h="$tmp/report-foreign"
for _ in 1 2; do
  out="$(run "$h" /bin/zsh Linux "$fake_curl; $as_root; $foreign_home"'; report_install v0.2.1 linux amd64')" || fail "foreign HOME: report_install failed"
  expect_eq "$out" "" "foreign HOME: prints nothing"
done
[ ! -e "$h/calls" ] || fail "foreign HOME without an id: a request was sent"
[ ! -e "$h/.config" ] || fail "foreign HOME without an id: a file was written"
# An id the member already keeps is sent from there too, the same every time.
mkdir -p "$h/.config/nan"
printf '0f8fad5b-d9cb-469f-a165-70867728950e\n' > "$h/.config/nan/install_id"
for _ in 1 2; do
  run "$h" /bin/zsh Linux "$fake_curl; $as_root; $foreign_home"'; report_install v0.2.1 linux amd64' >/dev/null
  expect_has "$(cat "$h/body")" '"install_id":"0f8fad5b-d9cb-469f-a165-70867728950e"' "foreign HOME with an id: reused"
done
expect_eq "$(wc -l < "$h/calls" | tr -d ' ')" 2 "foreign HOME with an id: one request per install"

# An id that cannot be kept is not sent: the next install would send another.
if [ "$(id -u)" != 0 ]; then
  h="$tmp/report-readonly"; mkdir -p "$h/.config"; chmod 500 "$h/.config"
  out="$(run "$h" /bin/zsh Linux "$fake_curl"'; report_install v0.2.1 linux amd64; echo "rc=$?"')" || true
  expect_eq "$out" "rc=0" "unwritable config: status 0 and silent"
  [ ! -e "$h/calls" ] || fail "unwritable config: an id that was not kept was sent"
  chmod 700 "$h/.config"
fi

# Installs at once agree on one id: the first to create the file wins and
# the others read it back.
h="$tmp/report-race"; mkdir -p "$h"
record_id='curl() { while [ $# -gt 0 ]; do case "$1" in --data) printf "%s\n" "$2" >> "$HOME/sent" ;; esac; shift; done; }'
for _ in 1 2 3 4 5 6 7 8; do
  run "$h" /bin/zsh Linux "$record_id"'; report_install v0.2.1 linux amd64' >/dev/null &
done
wait
id="$(cat "$h/.config/nan/install_id")"
expect_eq "$(wc -l < "$h/sent" | tr -d ' ')" 8 "race: one request per install"
expect_eq "$(grep -vc "\"install_id\":\"$id\"" "$h/sent" || true)" 0 "race: every install sent the id that was kept"
ls "$h/.config/nan" | grep -q '\.' && fail "race: temporary files left: $(ls -a "$h/.config/nan")"

# Opt-out: no request, nothing printed, nothing written.
for optout in NAN_TELEMETRY=0 DO_NOT_TRACK=1; do
  h="$tmp/optout-$optout"
  out="$(run "$h" /bin/zsh Linux "$fake_curl; $optout report_install v0.2.1 linux amd64")" || fail "$optout: report_install failed"
  expect_eq "$out" "" "$optout: prints nothing"
  [ ! -e "$h/calls" ] || fail "$optout: a request was sent"
  [ ! -e "$h/.config" ] || fail "$optout: a file was written"
done

# The endpoint is https, or http on this machine only (as the CLI's own
# NAN_API_URL override); any other base sends nothing, and the URL reaches
# curl as the value of --url.
for base in http://example.com http://127.0.0.1.evil.test ftp://example.com file:///etc/passwd -oops \
  http://127.0.0.1:80@example.com http://localhost:@example.com/ 'http://[::1]:1@example.com' https://user@example.com; do
  h="$tmp/report-base-$(printf %s "$base" | tr -c 'A-Za-z0-9' _)"
  run "$h" /bin/zsh Linux "$fake_curl; NAN_API_URL='$base' report_install v0.2.1 linux amd64" >/dev/null || fail "base $base: report_install failed"
  [ ! -e "$h/calls" ] || fail "base $base: a request was sent"
done
for base in http://127.0.0.1:8080 http://localhost:9 https://staging.example.com/ http://[::1]:7; do
  h="$tmp/report-base-ok-$(printf %s "$base" | tr -c 'A-Za-z0-9' _)"
  run "$h" /bin/zsh Linux "$fake_curl; NAN_API_URL='$base' report_install v0.2.1 linux amd64" >/dev/null || fail "base $base: report_install failed"
  expect_eq "$(cat "$h/url" 2>/dev/null)" "${base%/}/api/cli/install" "base $base: sent to it"
done
h="$tmp/report-url-flag"
run "$h" /bin/zsh Linux 'curl() { printf "%s\n" "$@" > "$HOME/args"; }; report_install v0.2.1 linux amd64' >/dev/null
expect_eq "$(grep -A1 -x -- --url "$h/args" | tail -1)" "https://cloud-api.nan.builders/api/cli/install" "the URL is the value of --url"

# A failing endpoint changes nothing: status 0, nothing printed.
h="$tmp/report-fail"
out="$(run "$h" /bin/zsh Linux 'curl() { echo "curl: (22) The requested URL returned error: 500" >&2; return 22; }; report_install v0.2.1 linux amd64; echo "rc=$?"')" || true
expect_eq "$out" "rc=0" "failing endpoint: status 0 and silent"

# A slow endpoint: the real curl against a socket that never answers gives
# up after two seconds, silently. Needs python3 for the socket.
if command -v python3 >/dev/null 2>&1; then
  h="$tmp/report-slow"; mkdir -p "$h"
  python3 -c 'import socket,sys,time
s=socket.socket(); s.bind(("127.0.0.1",0)); s.listen(8)
open(sys.argv[1],"w").write(str(s.getsockname()[1])); time.sleep(30)' "$h/port" &
  slow_pid=$!
  for _ in 1 2 3 4 5 6 7 8 9 10; do [ -s "$h/port" ] && break; sleep 0.2; done
  started=$SECONDS
  out="$(run "$h" /bin/zsh Linux "NAN_API_URL=http://127.0.0.1:$(cat "$h/port") report_install v0.2.1 linux amd64; echo \"rc=\$?\"")" || true
  elapsed=$((SECONDS - started))
  kill "$slow_pid" 2>/dev/null || true
  wait "$slow_pid" 2>/dev/null || true
  expect_eq "$out" "rc=0" "slow endpoint: status 0 and silent"
  [ "$elapsed" -le 4 ] || fail "slow endpoint: took ${elapsed}s, want at most 4"
fi

# --- terminal colors ---------------------------------------------------------
# Non-TTY output must contain no ANSI escape bytes and no literal \033[.
out="$(run "$tmp/color-pipe" /bin/zsh Linux 'log "nan-cli ${BOLD}v0.2.52${RESET} (linux/amd64)"')"
expect_eq "$out" "✓ nan-cli v0.2.52 (linux/amd64)" "colors: plain text when stdout is not a tty"

if command -v python3 >/dev/null 2>&1; then
  run_tty() {
    local env_args=("HOME=$tmp/color-tty" "PATH=/usr/bin:/bin")
    while [ $# -gt 1 ]; do env_args+=("$1"); shift; done
    mkdir -p "$tmp/color-tty"
    python3 -c '
import errno, os, pty, subprocess, sys
master, slave = pty.openpty()
p = subprocess.Popen(sys.argv[1:], stdin=subprocess.DEVNULL, stdout=slave, stderr=slave)
os.close(slave)
chunks = []
while True:
    try:
        data = os.read(master, 4096)
    except OSError as e:
        if e.errno == errno.EIO:
            break
        raise
    if not data:
        break
    chunks.append(data)
os.close(master)
rc = p.wait()
sys.stdout.buffer.write(b"".join(chunks).replace(b"\r\n", b"\n"))
sys.exit(rc)
' env -i "${env_args[@]}" bash -c 'source "$1"; eval "$2"' _ "$installer" "$1"
  }

  # On a TTY, color variables must hold real ESC bytes (not literal "\033[")
  # so interpolated ${BOLD}/${RESET} render instead of printing raw escapes,
  # while literal backslashes in paths stay untouched.
  out="$(run_tty 'TERM=xterm-256color' 'log "nan-cli ${BOLD}v0.2.52${RESET} (linux/amd64)"; log "installed ${BOLD}v0.2.52${RESET} to /tmp/a\\nb/nan"; info "fetching"; warn "careful"; err "boom"')"
  case "$out" in *'\033['*) fail "colors (tty): literal \\033[ printed"$'\n'"$out" ;; esac
  expect_has "$out" $'\033[32m✓\033[0m nan-cli \033[1mv0.2.52\033[0m (linux/amd64)' "colors (tty): log renders green check and bold version"
  expect_has "$out" $'\033[32m✓\033[0m installed \033[1mv0.2.52\033[0m to /tmp/a\\nb/nan' "colors (tty): backslashes in path stay literal"
  expect_has "$out" $'\033[36m‣\033[0m fetching' "colors (tty): info renders cyan bullet"
  expect_has "$out" $'\033[33m⚠\033[0m careful' "colors (tty): warn renders yellow warning"
  expect_has "$out" $'\033[31m✗\033[0m boom' "colors (tty): err renders red cross"

  # NO_COLOR=1 and TERM=dumb suppress ANSI escapes even on a TTY; empty
  # NO_COLOR keeps colors per no-color.org.
  out="$(run_tty 'TERM=xterm-256color' 'NO_COLOR=1' 'log "nan-cli ${BOLD}v0.2.52${RESET} (linux/amd64)"')"
  expect_eq "$out" "✓ nan-cli v0.2.52 (linux/amd64)" "colors (tty): NO_COLOR=1 disables ANSI escapes"

  out="$(run_tty 'TERM=xterm-256color' 'NO_COLOR=' 'log "nan-cli ${BOLD}v0.2.52${RESET} (linux/amd64)"')"
  expect_eq "$out" $'\033[32m✓\033[0m nan-cli \033[1mv0.2.52\033[0m (linux/amd64)' "colors (tty): empty NO_COLOR keeps colors"

  out="$(run_tty 'TERM=dumb' 'log "nan-cli ${BOLD}v0.2.52${RESET} (linux/amd64)"')"
  expect_eq "$out" "✓ nan-cli v0.2.52 (linux/amd64)" "colors (tty): TERM=dumb disables ANSI escapes"
fi

if [ "$failures" -ne 0 ]; then
  printf '%d failure(s)\n' "$failures" >&2
  exit 1
fi
echo "install.sh PATH logic: all cases pass"
