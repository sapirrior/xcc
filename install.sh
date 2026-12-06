#!/usr/bin/env bash
set -euo pipefail

REPO_URL="${XCC_REPO_URL:-https://github.com/sapirrior/xcc.git}"
START_DIR="$(pwd)"
TMP_DIR="$(mktemp -d)"

cleanup() {
    rm -rf "$TMP_DIR"
}
trap cleanup EXIT

log() {
    printf '[xcc-install] %s\n' "$*"
}

die() {
    printf '[xcc-install] error: %s\n' "$*" >&2
    exit 1
}

need_cmd() {
    command -v "$1" >/dev/null 2>&1
}

run_priv() {
    if [ "$(id -u)" -eq 0 ]; then
        "$@"
    elif need_cmd sudo; then
        sudo "$@"
    else
        die "root or sudo is required to run: $*"
    fi
}

install_rustup() {
    if need_cmd cargo && need_cmd rustc; then
        log "Rust already installed ($(rustc --version))"
        return
    fi
    log "Installing Rust via rustup..."
    if ! need_cmd curl; then
        die "curl is required to install rustup"
    fi
    curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh -s -- -y
    if [ -f "$HOME/.cargo/env" ]; then
        # shellcheck disable=SC1091
        . "$HOME/.cargo/env"
    fi
    export PATH="$HOME/.cargo/bin:$PATH"
    need_cmd cargo || die "cargo still not found after rustup install"
}

setup_termux() {
    log "Detected Termux (Android)"
    local pkgs=()
    need_cmd git || pkgs+=(git)
    need_cmd cargo || pkgs+=(rust)
    need_cmd cc || need_cmd clang || pkgs+=(clang)
    need_cmd cmake || pkgs+=(cmake)
    need_cmd make || pkgs+=(make)
    need_cmd pkg-config || pkgs+=(pkg-config)

    if [ "${#pkgs[@]}" -gt 0 ]; then
        log "Installing Termux packages: ${pkgs[*]}"
        pkg update -y
        pkg install -y "${pkgs[@]}"
    fi
}

setup_macos() {
    log "Detected macOS"
    if ! xcode-select -p >/dev/null 2>&1; then
        log "Xcode Command Line Tools not found; triggering installer..."
        xcode-select --install || true
        die "Please finish installing Xcode Command Line Tools and re-run install.sh"
    fi
    if need_cmd brew; then
        local pkgs=()
        need_cmd git || pkgs+=(git)
        need_cmd cmake || pkgs+=(cmake)
        if [ "${#pkgs[@]}" -gt 0 ]; then
            log "Installing Homebrew packages: ${pkgs[*]}"
            brew install "${pkgs[@]}"
        fi
    else
        need_cmd git || die "git is required (install Xcode CLT or Homebrew)"
        need_cmd cmake || die "cmake is required (install Homebrew and run: brew install cmake)"
    fi
    install_rustup
}

setup_linux() {
    log "Detected Linux"
    if need_cmd apt-get; then
        local pkgs=()
        need_cmd git || pkgs+=(git)
        need_cmd curl || pkgs+=(curl)
        need_cmd cc || pkgs+=(build-essential)
        need_cmd cmake || pkgs+=(cmake)
        need_cmd pkg-config || pkgs+=(pkg-config)
        if [ "${#pkgs[@]}" -gt 0 ]; then
            log "Installing apt packages: ${pkgs[*]}"
            run_priv apt-get update -y
            run_priv apt-get install -y "${pkgs[@]}"
        fi
    elif need_cmd dnf; then
        local pkgs=()
        need_cmd git || pkgs+=(git)
        need_cmd curl || pkgs+=(curl)
        need_cmd cc || pkgs+=(gcc gcc-c++ make)
        need_cmd cmake || pkgs+=(cmake)
        need_cmd pkg-config || pkgs+=(pkgconf-pkg-config)
        if [ "${#pkgs[@]}" -gt 0 ]; then
            log "Installing dnf packages: ${pkgs[*]}"
            run_priv dnf install -y "${pkgs[@]}"
        fi
    elif need_cmd pacman; then
        local pkgs=()
        need_cmd git || pkgs+=(git)
        need_cmd curl || pkgs+=(curl)
        need_cmd cc || pkgs+=(base-devel)
        need_cmd cmake || pkgs+=(cmake)
        if [ "${#pkgs[@]}" -gt 0 ]; then
            log "Installing pacman packages: ${pkgs[*]}"
            run_priv pacman -Sy --noconfirm --needed "${pkgs[@]}"
        fi
    elif need_cmd apk; then
        local pkgs=()
        need_cmd git || pkgs+=(git)
        need_cmd curl || pkgs+=(curl)
        need_cmd cc || pkgs+=(build-base)
        need_cmd cmake || pkgs+=(cmake)
        need_cmd pkg-config || pkgs+=(pkgconf)
        if [ "${#pkgs[@]}" -gt 0 ]; then
            log "Installing apk packages: ${pkgs[*]}"
            run_priv apk add --no-cache "${pkgs[@]}"
        fi
    elif need_cmd zypper; then
        local pkgs=()
        need_cmd git || pkgs+=(git)
        need_cmd curl || pkgs+=(curl)
        need_cmd cc || pkgs+=(gcc gcc-c++ make)
        need_cmd cmake || pkgs+=(cmake)
        need_cmd pkg-config || pkgs+=(pkg-config)
        if [ "${#pkgs[@]}" -gt 0 ]; then
            log "Installing zypper packages: ${pkgs[*]}"
            run_priv zypper --non-interactive install "${pkgs[@]}"
        fi
    else
        log "Unknown Linux distro; assuming git, curl, cc, and cmake are installed"
    fi
    install_rustup
}

detect_and_setup() {
    local uname_s
    uname_s="$(uname -s 2>/dev/null || echo unknown)"
    local uname_o
    uname_o="$(uname -o 2>/dev/null || echo unknown)"

    if [[ "${PREFIX:-}" == *termux* ]] || [ "$uname_o" = "Android" ]; then
        setup_termux
    elif [ "$uname_s" = "Darwin" ]; then
        setup_macos
    elif [ "$uname_s" = "Linux" ]; then
        setup_linux
    elif [[ "$uname_s" == MINGW* ]] || [[ "$uname_s" == MSYS* ]] || [[ "$uname_s" == CYGWIN* ]]; then
        log "Detected Windows shell ($uname_s)"
        need_cmd git || die "git is required"
        need_cmd cargo || die "Install Rust from https://rustup.rs/ and re-run"
    else
        die "Unsupported OS: $uname_s"
    fi
}

main() {
    detect_and_setup

    log "Cloning $REPO_URL..."
    git clone --depth 1 "$REPO_URL" "$TMP_DIR/xcc"

    log "Building xcc in release mode..."
    (cd "$TMP_DIR/xcc" && cargo build --release)

    local bin_name="xcc"
    if [ -f "$TMP_DIR/xcc/target/release/xcc.exe" ]; then
        bin_name="xcc.exe"
    fi

    cp "$TMP_DIR/xcc/target/release/$bin_name" "$START_DIR/$bin_name"
    chmod +x "$START_DIR/$bin_name"

    printf '\n'
    log "Done! Built binary placed at: $START_DIR/$bin_name"
    log "You can move it anywhere in your PATH, for example:"
    if [[ "${PREFIX:-}" == *termux* ]]; then
        log "  mv \"$START_DIR/$bin_name\" \"$PREFIX/bin/\""
    else
        log "  sudo mv \"$START_DIR/$bin_name\" /usr/local/bin/"
        log "  # or: mkdir -p ~/.local/bin && mv \"$START_DIR/$bin_name\" ~/.local/bin/"
    fi
}

main "$@"
