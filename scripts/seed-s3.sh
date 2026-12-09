#!/usr/bin/env bash
# Seed an S3-compatible store with representative canonical objects.
#
# Configure rclone's S3 backend in the environment, for example:
#   export RCLONE_S3_PROVIDER=Ceph
#   export RCLONE_S3_ENDPOINT=https://radosgw.example.com:443/
#   export RCLONE_S3_ACCESS_KEY_ID=...
#   export RCLONE_S3_SECRET_ACCESS_KEY=...
#
# For local development, run `rclone serve s3` first (see README) and use
# provider "Rclone" with the endpoint it prints.
set -euo pipefail

# All settings come from RCLONE_S3_*, so do not read a user config file.
export RCLONE_CONFIG="${RCLONE_CONFIG:-/dev/null}"

tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT


paths=(
  focal/20.04.6/ubuntu-server/ubuntu-server_live_20.04.6_amd64_20200418.iso
  focal/20.04.6/ubuntu/ubuntu_desktop_20.04.6_amd64_20200418.iso
  jammy/22.04.5/kubuntu/kubuntu_desktop_22.04.5_amd64_20220418.iso
  jammy/22.04.5/ubuntu-server/ubuntu-server_live_22.04.5_amd64_20220418.iso
  jammy/22.04.5/ubuntu/ubuntu_desktop_22.04.5_amd64_20220418.iso
  noble/24.04-beta/ubuntu/ubuntu_desktop_24.04-beta_amd64_20240322.iso
  noble/24.04.3/edubuntu/edubuntu_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/lubuntu/lubuntu_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntu-base/ubuntu-base_24.04.3_amd64_20240418.tar.gz
  noble/24.04.3/ubuntu-base/ubuntu-base_24.04.3_arm64_20240418.tar.gz
  noble/24.04.3/ubuntu-budgie/ubuntu-budgie_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntu-mate/ubuntu-mate_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntu-server/ubuntu-server_live_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntu-server/ubuntu-server_live_24.04.3_arm64_20240418.iso
  noble/24.04.3/ubuntu-unity/ubuntu-unity_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_arm64_20240418.iso
  noble/24.04.3/ubuntucinnamon/ubuntucinnamon_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntukylin/ubuntukylin_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/ubuntustudio/ubuntustudio_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/xubuntu/xubuntu_desktop_24.04.3_amd64_20240418.iso
  noble/24.04.3/xubuntu/xubuntu_minimal_24.04.3_amd64_20240418.iso
  noble/24.04.5/kubuntu/kubuntu_desktop_24.04.5_amd64_20240418.iso
  noble/24.04.5/ubuntu-mini-iso/ubuntu-mini-iso_24.04.5_amd64_20240418.iso
  noble/24.04/ubuntu-core/ubuntu-core_24_amd64_20240419.img.xz
  noble/24.04/ubuntu-core/ubuntu-core_24_arm64_20240419.img.xz
  noble/24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240418.iso
  noble/24.04/ubuntu-server/ubuntu-server_preinstalled_24.04_arm64_20240418.img.xz
  noble/24.04/ubuntu-wsl/ubuntu-wsl_24.04_amd64_20240418.wsl
  noble/24.04/ubuntu-wsl/ubuntu-wsl_24.04_arm64_20240418.wsl
  resolute/26.04.1/kubuntu/kubuntu_desktop_26.04.1_amd64_20260418.iso
  resolute/26.04.1/ubuntu-server/ubuntu-server_live_26.04.1_amd64_20260418.iso
  resolute/26.04.1/ubuntu-server/ubuntu-server_live_26.04.1_arm64_20260418.iso
  resolute/26.04.1/ubuntu/ubuntu_desktop_26.04.1_amd64_20260418.iso
  resolute/26.04.1/ubuntu/ubuntu_desktop_26.04.1_arm64_20260418.iso
  resolute/26.04/ubuntu-base/ubuntu-base_26.04_amd64_20260418.tar.gz
  resolute/26.04/ubuntu-server/ubuntu-server_live_26.04_amd64_20260418.iso
  resolute/26.04/ubuntu-wsl/ubuntu-wsl_26.04_amd64_20260418.wsl
  stonking/26.10/ubuntu-server/ubuntu-server_live_26.10_amd64_20260418.iso
  stonking/26.10/ubuntu/ubuntu_desktop_26.10_amd64_20260418.iso
  trusty/14.04.6/ubuntu/ubuntu_desktop_14.04.6_amd64_20140412.iso
)

declare -A seen=()

for basepath in "${paths[@]}"; do
  container="${basepath%%/*}"
  if [[ -z "${seen[$container]:-}" ]]; then
    rclone mkdir ":s3:${container}"
    seen[$container]=1
  fi
  for ext in "" ".manifest" ".list" ".sha256" ".sha256.gpg" ".zsync"; do
    object="${basepath#*/}${ext}"
    size=$(( (RANDOM % 4 + 1) * 512 ))
    echo "${object} " >"$tmp"
    head -c "$size" /dev/urandom >>"$tmp"
    rclone copyto "$tmp" ":s3:${container}/${object}"
  done
done
