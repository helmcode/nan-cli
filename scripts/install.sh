#!/usr/bin/env bash
set -euo pipefail

# Overridable so a fork can install its own build, and so the failure paths
# below can be exercised against a repo that is not there.
REPO="${REPO:-helmcode/nan-cli}"
# The directory the one-liner uses. Kept separate from INSTALL_DIR because
# check_path only edits a shell profile for this default: a custom INSTALL_DIR
# is a deliberate choice and must not come with a silent profile edit.
DEFAULT_INSTALL_DIR="$HOME/.local/bin"
# As root with no INSTALL_DIR (`curl ... | sudo bash`), $HOME is root's home on
# most systems: installing there, and editing root's profile, would leave the
# person who ran sudo with "command not found". Keep the machine-wide default.
ROOT_DEFAULT=""
if [ -z "${INSTALL_DIR:-}" ] && [ "$(id -u)" = 0 ]; then
  INSTALL_DIR="/usr/local/bin"
  ROOT_DEFAULT=1
fi
INSTALL_DIR="${INSTALL_DIR:-$DEFAULT_INSTALL_DIR}"
VERSION="${VERSION:-}"

if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-}" != "dumb" ]; then
  BOLD=$'\033[1m'
  GREEN=$'\033[32m'
  CYAN=$'\033[36m'
  YELLOW=$'\033[33m'
  RED=$'\033[31m'
  RESET=$'\033[0m'
else
  BOLD=""
  GREEN=""
  CYAN=""
  YELLOW=""
  RED=""
  RESET=""
fi

log()  { printf '%s✓%s %s\n' "$GREEN" "$RESET" "$1"; }
info() { printf '%s‣%s %s\n' "$CYAN" "$RESET" "$1"; }
warn() { printf '%s⚠%s %s\n' "$YELLOW" "$RESET" "$1"; }
err()  { printf '%s✗%s %s\n' "$RED" "$RESET" "$1" >&2; }

detect_arch() {
  local arch
  arch="$(uname -m)"
  case "$arch" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *) err "unsupported arch: $arch"; exit 1 ;;
  esac
}

detect_os() {
  local os
  os="$(uname -s)"
  case "$os" in
    Linux)  echo "linux" ;;
    Darwin) echo "darwin" ;;
    *)      err "unsupported os: $os"; exit 1 ;;
  esac
}

get_latest_version() {
  # A token if one is around. The unauthenticated API allows 60 requests an
  # hour per IP, which anyone behind a shared address - an office, a CI runner,
  # a phone tether - can be on the wrong side of through no fault of their own.
  #
  # Two branches and no array. macOS ships bash 3.2.57, frozen in 2007 by its
  # licence, and there "${arr[@]}" on an EMPTY array under `set -u` is an
  # unbound variable - fixed in bash 4.4, which no Mac has. That is not an edge
  # case, it is every Mac: the script died on its first request and then blamed
  # the GitHub rate limit for it.
  #
  # `|| true` on the pipeline, because the caller decides what an empty answer
  # means. Without it `set -euo pipefail` kills the script where grep finds no
  # tag_name - which is the rate-limited case - and the message explaining it
  # never runs.
  local url="https://api.github.com/repos/$REPO/releases/latest"
  local token="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
  if [ -n "$token" ]; then
    curl -sL -H "Authorization: Bearer $token" "$url" | grep '"tag_name"' | cut -d'"' -f4 || true
  else
    curl -sL "$url" | grep '"tag_name"' | cut -d'"' -f4 || true
  fi
}

# An unauthenticated GitHub API is rate limited per IP, so this call can come
# back empty for reasons that have nothing to do with this repo. Without this
# check the empty version went straight into the archive name, and what the
# person saw was curl failing on a URL with a hole in it - which says nothing
# about what actually happened or what to do next.
require_version() {
  if [ -n "$1" ]; then
    return 0
  fi
  err "could not work out the latest version from the GitHub API"
  err "the usual cause is its rate limit on unauthenticated requests, which passes"
  err "wait a few minutes, or pick a version yourself:"
  printf "    VERSION=v0.1.20 curl -fsSL https://nan.builders/install | bash
" >&2
  err "the releases are at https://github.com/$REPO/releases"
  exit 1
}

verify_checksum() {
  local file="$1" expected="$2"
  local actual
  if command -v sha256sum &>/dev/null; then
    actual="$(sha256sum "$file" | cut -d' ' -f1)"
  elif command -v shasum &>/dev/null; then
    actual="$(shasum -a 256 "$file" | cut -d' ' -f1)"
  else
    # Not a warning. The checksum is the only thing standing between this
    # script and a binary that is not the one the release published, so
    # carrying on without it installs exactly what the check exists to catch.
    err "no sha256 tool found (sha256sum or shasum), so the download cannot be verified"
    err "install one of them, or take the release from"
    err "  https://github.com/$REPO/releases"
    exit 1
  fi
  if [ "$actual" != "$expected" ]; then
    err "checksum mismatch"
    err "  expected: $expected"
    err "  got:      $actual"
    exit 1
  fi
}

# The checksum above says the download arrived whole. It does not say who
# built it: the release that serves the archive serves checksums.txt too, so a
# release someone else published matches its own numbers perfectly.
#
# The build provenance is the part that answers that, and `gh` is what reads
# it. Not everyone has gh, and refusing to install without it would only teach
# people to skip the step - so this asks where it can, and is careful about the
# difference between "this binary is not what it claims to be" and "I could not
# reach GitHub to find out".
verify_provenance() {
  local file="$1" out

  if ! command -v gh &>/dev/null; then
    info "gh is not installed, so the build provenance was not checked"
    info "  to check it yourself later: gh attestation verify <file> --repo $REPO"
    return 0
  fi

  if out="$(gh attestation verify "$file" --repo "$REPO" 2>&1)"; then
    log "provenance verified: built by $REPO on GitHub Actions"
    return 0
  fi

  # Nothing recorded against these bytes, which is a 404 from the attestations
  # API. Two different things look identical from out here: a release from
  # before this repo signed anything, and an archive that is not the one it
  # signed - because a replaced archive has a digest nothing was ever signed
  # for. So this is a notice by default and not a guarantee, and it is fatal
  # for anyone who sets REQUIRE_PROVENANCE, which every release from now on
  # can satisfy.
  case "$out" in
    *"HTTP 404"*|*"no attestations found"*)
      if [ -n "${REQUIRE_PROVENANCE:-}" ]; then
        err "no build provenance is recorded for this archive"
        err "nothing was installed, because REQUIRE_PROVENANCE is set"
        exit 1
      fi
      warn "no build provenance is recorded for this archive"
      warn "releases published before this repo started signing carry none"
      warn "  REQUIRE_PROVENANCE=1 refuses to install those"
      return 0
      ;;
  esac

  # Something was recorded and it did not match, or gh could not ask. Asking
  # the API something trivial tells those apart: if it answers, gh works, and
  # the refusal above was about this archive.
  if gh api rate_limit >/dev/null 2>&1; then
    err "the build provenance of this archive does not check out"
    err "it is not what $REPO published, whatever its checksum says"
    err "nothing was installed"
    exit 1
  fi
  warn "could not reach GitHub to check the build provenance"
  warn "the checksum did match, so this is most likely the network"
}

install_bin() {
  local src="$1" dest_dir="$2"
  if install -d "$dest_dir" && install -m 755 "$src" "$dest_dir/nan" 2>/dev/null; then
    return 0
  fi
  # A directory root made under the user's home (an old `sudo pip install
  # --user`, say) is fixed once with chown; sudo-installing into it every time
  # only keeps it root-owned.
  local anc="$dest_dir"
  while [ ! -e "$anc" ]; do anc="$(dirname "$anc")"; done
  case "$anc" in
    "$HOME"/*) [ -w "$anc" ] || warn "$anc is not writable by you; to fix it for good: sudo chown -R \"\$(id -un)\" $(quote_for_shell "$anc")" ;;
  esac
  warn "no write access to $dest_dir, retrying with sudo..."
  sudo install -d "$dest_dir" && sudo install -m 755 "$src" "$dest_dir/nan"
}

# The shell the member logs in with, by name (zsh, bash, fish...). It is
# $SHELL and not the shell running this script, which under `curl | bash` is
# always bash.
login_shell() { basename "${SHELL:-sh}"; }

# The startup file a new terminal of that shell reads.
shell_profile() {
  case "$(login_shell)" in
    zsh)  echo "${ZDOTDIR:-$HOME}/.zshrc" ;;
    # macOS terminals start login shells, which read .bash_profile and not
    # .bashrc. Linux terminals start interactive non-login shells, which read
    # .bashrc and not .bash_profile.
    bash) if [ "$(detect_os)" = "darwin" ]; then echo "$HOME/.bash_profile"; else echo "$HOME/.bashrc"; fi ;;
    fish) echo "${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish" ;;
    *)    echo "$HOME/.profile" ;;
  esac
}

# $1 as one literal word for the login shell: single-quoted, so $, `, spaces
# and double quotes inside it mean nothing. A ' inside is closed, escaped and
# reopened in sh/bash/zsh; fish escapes it (and backslashes) in place.
quote_for_shell() {
  if [ "$(login_shell)" = "fish" ]; then
    printf "'%s'" "$(printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e "s/'/\\\\'/g")"
  else
    printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"
  fi
}

# The line that puts $1 first on PATH, in the login shell's syntax. Prepended,
# so an older nan later in PATH (say /usr/local/bin) loses. The default
# directory is written as "$HOME/.local/bin" - expanded by the shell that reads
# it, so whatever characters the home path holds need no quoting.
path_line() {
  local dir_word
  if [ "$1" = "$DEFAULT_INSTALL_DIR" ]; then
    dir_word='"$HOME/.local/bin"'
  else
    dir_word="$(quote_for_shell "$1")"
  fi
  if [ "$(login_shell)" = "fish" ]; then
    echo "fish_add_path $dir_word"
  else
    echo "export PATH=$dir_word:\"\$PATH\""
  fi
}

# Make a new terminal find nan. Only the default directory gets a profile
# edit: a custom INSTALL_DIR is a deliberate choice, so for it this prints the
# line and leaves the files alone.
check_path() {
  local dir="$1" profile line
  case ":$PATH:" in
    *":$dir:"*) info "$dir is already in PATH"; return ;;
  esac

  line="$(path_line "$dir")"
  if [ "$dir" != "$DEFAULT_INSTALL_DIR" ]; then
    warn "$dir is not in your PATH; add this line to your shell profile:"
    printf "    %s\n" "$line"
    return
  fi

  profile="$(shell_profile)"
  if grep -qxF "$line" "$profile" 2>/dev/null; then
    warn "$profile already adds $dir, but this terminal predates it: open a new one"
    return
  fi
  if ! { mkdir -p "$(dirname "$profile")" && printf '\n# Added by the nan installer\n%s\n' "$line" >> "$profile"; } 2>/dev/null; then
    warn "could not write $profile; add this line to it yourself:"
    printf "    %s\n" "$line"
    return
  fi
  case "$(login_shell)" in
    zsh|bash|fish) ;;
    *)
      warn "wrote $profile, but your shell ($(login_shell)) may not read it;"
      warn "if your shell doesn't read ~/.profile, add this line yourself: $line"
      return
      ;;
  esac
  log "added $dir to PATH in $profile"
  warn "open a new terminal to use nan, or run: source $(quote_for_shell "$profile")"
}

# A nan that was on PATH before this install and lives somewhere else, most
# often /usr/local/bin from the installer's old default. It can keep running
# instead of the new one, and silently.
warn_if_shadowed() {
  local found="$1" install_dir="$2" found_dir
  [ -n "$found" ] || return 0
  found_dir="$(CDPATH= cd "$(dirname "$found")" 2>/dev/null && pwd -P)" || return 0
  [ "$found_dir" != "$(CDPATH= cd "$install_dir" 2>/dev/null && pwd -P)" ] || return 0
  warn "an older nan at $found may run instead of $install_dir/nan"
  if [ -w "$found_dir" ]; then
    warn "remove it: rm $(quote_for_shell "$found")"
  else
    warn "remove it: sudo rm $(quote_for_shell "$found")"
  fi
}

# new_uuid prints a random (version 4) UUID in lowercase, the form the CLI
# reads back. od and tr, so it works on bash 3.2 and without uuidgen.
new_uuid() {
  local h
  h="$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')" || return 1
  [ "${#h}" -eq 32 ] || return 1
  printf '%s-%s-4%s-%x%s-%s\n' "${h:0:8}" "${h:8:4}" "${h:13:3}" \
    $(((0x${h:16:1} & 3) | 8)) "${h:17:3}" "${h:20:12}"
}

# read_install_id <file> prints the id in <file> when it is a valid,
# lowercase, non-nil UUID, and nothing otherwise. Always status 0. Only a
# regular file is read, and at most 64 bytes of it, so a FIFO or a link to
# /dev/zero left at that path cannot hang the install.
read_install_id() {
  local id="" uuid_re='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  if [ -f "$1" ] && [ -r "$1" ]; then
    id="$(head -c 64 "$1" 2>/dev/null | head -n 1 | tr -d '[:space:]')" || id=""
  fi
  if [[ $id =~ $uuid_re ]] && [ "$id" != 00000000-0000-0000-0000-000000000000 ]; then
    printf '%s' "$id"
  fi
  return 0
}

# home_is_mine succeeds when $HOME belongs to whoever runs the installer.
# Under `sudo` it can still be the member's, and a root-owned ~/.config/nan
# there would lock the CLI out of its own directory, so the installer writes
# no id into a HOME it does not own. Root with its own HOME (a container,
# `sudo -H`) passes, and creating the id there is as safe as for anyone.
home_is_mine() { [ -O "$HOME" ]; }

# create_install_id <file> writes a new id to <file>, only for the member
# (umask 077), unless a valid one is already there. A missing file is created
# with a hard link, which fails instead of overwriting when another install
# or the CLI (which creates it the same way) got there first: that id is the
# one kept. Read the file back for the id that won. Always status 0.
create_install_id() {
  (
    umask 077
    mkdir -p "$(dirname "$1")" || exit 1
    new_uuid > "$1.$$" || { rm -f "$1.$$"; exit 1; }
    # Existence first: a file that exists only ever goes from invalid to
    # valid, so checking it before its content never replaces an id another
    # run has just linked.
    if [ -e "$1" ] || [ -L "$1" ]; then
      if [ -z "$(read_install_id "$1")" ]; then
        # mv onto a link to a directory would move into the directory:
        # replace the link itself, as the CLI does.
        if [ -L "$1" ] && [ -d "$1" ]; then rm -f "$1"; fi
        mv -f "$1.$$" "$1"
      fi
    else
      ln "$1.$$" "$1"
    fi
    rm -f "$1.$$"
  ) >/dev/null 2>&1 || true
}

# report_install <version> <os> <arch> tells nan.builders that the CLI was
# installed, so installs that never sign in are counted. The request carries
# a random install id, the version, the OS and the architecture, and nothing
# else. The id is the one in ~/.config/nan/install_id, shared with the CLI,
# so a reinstall or an update is not a new install; an id that cannot be kept
# there is never sent, because the next install would send another. Best
# effort: two seconds at most, every failure ignored, nothing printed.
# NAN_TELEMETRY=0 or DO_NOT_TRACK=1 turns it off.
report_install() {
  local version="${1#v}" os="$2" arch="$3" id_file="$HOME/.config/nan/install_id" install_id
  local version_re='^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$'
  local base="${NAN_API_URL:-https://cloud-api.nan.builders}"
  local local_re='^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]{1,5})?(/|$)'
  [ "${NAN_TELEMETRY:-}" != 0 ] || return 0
  [ "${DO_NOT_TRACK:-}" != 1 ] || return 0
  [[ $version =~ $version_re ]] || return 0
  [ "$os" != darwin ] || os=macos
  # Like the CLI's own override: https, or http only on this machine. Anything
  # else sends nothing. No user info: curl would read
  # http://127.0.0.1:80@host as a login for host.
  [[ $base != *@* ]] || return 0
  [[ $base == https://* || $base =~ $local_re ]] || return 0
  base="${base%/}"

  install_id="$(read_install_id "$id_file")"
  if [ -z "$install_id" ]; then
    home_is_mine || return 0
    create_install_id "$id_file"
    install_id="$(read_install_id "$id_file")"
    [ -n "$install_id" ] || return 0
  fi

  curl -fsS -o /dev/null --max-time 2 -X POST -H 'Content-Type: application/json' \
    --data "{\"install_id\":\"$install_id\",\"app_version\":\"$version\",\"os\":\"$os\",\"arch\":\"$arch\"}" \
    --url "$base/api/cli/install" >/dev/null 2>&1 || true
}

main() {
  local os arch version archive url checksums_url expected_checksum existing_nan

  os="$(detect_os)"
  arch="$(detect_arch)"

  if [ -z "$VERSION" ]; then
    info "fetching latest release..."
    version="$(get_latest_version || true)"
    require_version "$version"
  else
    version="$VERSION"
  fi

  log "nan-cli ${BOLD}${version}${RESET} (${os}/${arch})"

  archive="nan-cli_${version}_${os}_${arch}.tar.gz"
  url="https://github.com/$REPO/releases/download/${version}/${archive}"
  checksums_url="https://github.com/$REPO/releases/download/${version}/checksums.txt"

  tmpdir="$(mktemp -d)"
  trap 'rm -rf "$tmpdir"' EXIT

  info "downloading ${archive}..."
  curl -fsSL "$url" -o "$tmpdir/$archive"

  info "verifying checksum..."
  expected_checksum="$(curl -fsSL "$checksums_url" | grep "$archive" | cut -d' ' -f1)"
  verify_checksum "$tmpdir/$archive" "$expected_checksum"

  info "checking who built it..."
  verify_provenance "$tmpdir/$archive"

  tar xz -C "$tmpdir" -f "$tmpdir/$archive"

  existing_nan="$(type -P nan 2>/dev/null || true)"

  [ -z "$ROOT_DEFAULT" ] || info "running as root: installing machine-wide to $INSTALL_DIR (set INSTALL_DIR to change)"
  info "installing to ${INSTALL_DIR}/nan..."
  install_bin "$tmpdir/nan" "$INSTALL_DIR"

  log "installed ${BOLD}${version}${RESET} to ${INSTALL_DIR}/nan"
  warn_if_shadowed "$existing_nan" "$INSTALL_DIR"
  check_path "$INSTALL_DIR"
  report_install "$version" "$os" "$arch" || true
}

if [ -z "${BASH_SOURCE[0]:-}" ] || [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi
