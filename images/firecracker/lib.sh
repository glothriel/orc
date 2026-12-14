#!/bin/bash
# Shared helpers of build-rootfs.sh, build-boot.sh and build.sh. Source it.
# The artifact types are the contract with the worker's artifact package.

RUNNER_IMAGE=${RUNNER_IMAGE:-orc-sandbox-runner}
DEFAULT_CACHE=${DEFAULT_CACHE:-$HOME/.orc/artifacts}
ROOTFS_TYPE=application/vnd.orc.sandbox.rootfs.v1.ext4+zstd
BOOT_TYPE=application/vnd.orc.sandbox.boot.v1
KERNEL_TYPE=application/vnd.orc.sandbox.kernel.v1
INITRD_TYPE=application/vnd.orc.sandbox.initrd.v1

die() { echo "$(basename "$0"): $*" >&2; exit 1; }

# sha256_of FILE prints the hex digest.
sha256_of() { sha256sum "$1" | cut -d' ' -f1; }

# cache_dir CACHE DIGEST_HEX makes and prints <cache>/blobs/sha256-<hex>.
cache_dir() {
  local d=$1/blobs/sha256-$2
  mkdir -p "$d"
  echo "$d"
}

# cache_put FILE DEST places FILE sparse (all-zero blocks are not written).
cache_put() {
  cp --sparse=always "$1" "$2.tmp.$$"
  mv "$2.tmp.$$" "$2"
}

# cache_local CACHE NAME HEX records sha256:HEX as the digest of local:NAME.
cache_local() {
  mkdir -p "$1/local"
  echo "sha256:$3" > "$1/local/$2.tmp.$$"
  mv "$1/local/$2.tmp.$$" "$1/local/$2"
}

# push_artifact REF ARTIFACT_TYPE FILE:LAYER_TYPE... pushes the files as
# layers of one artifact. Runs in the files' directory so that the layer
# titles are plain file names. Credentials come from the docker config.
push_artifact() {
  local ref=$1 type=$2
  shift 2
  command -v oras >/dev/null || die "oras is needed for --push"
  oras push --artifact-type "$type" "$ref" "$@"
}

# parse_args "$@" sets PUSH, LOCAL, CACHE and POSITIONAL.
parse_args() {
  PUSH= LOCAL= CACHE=$DEFAULT_CACHE POSITIONAL=()
  while (($#)); do
    case $1 in
      --push) PUSH=${2:?--push needs a reference}; shift 2 ;;
      --local) LOCAL=${2:?--local needs a name}; shift 2 ;;
      --cache) CACHE=${2:?--cache needs a directory}; shift 2 ;;
      -*) die "unknown option $1" ;;
      *) POSITIONAL+=("$1"); shift ;;
    esac
  done
  if [[ -n $PUSH && -n $LOCAL ]] || [[ -z $PUSH && -z $LOCAL ]]; then
    die "give exactly one of --push REF and --local NAME"
  fi
}
