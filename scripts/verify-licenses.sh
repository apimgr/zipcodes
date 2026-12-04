#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202612022328-git
# @@Author           :  APIManager maintainers
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  LICENSE.md
# @@Copyright        :  Copyright (c) 2026 APIManager
# @@Created          :  Wednesday, December 02, 2026 13:05 EST
# @@File             :  scripts/verify-licenses.sh
# @@Description      :  Scan shipped Go packages for incompatible licenses and save notices.
# @@Changelog        :  Add isolated license verification and notice generation.
# @@TODO             :  None
# @@Other            :  Requires go-licenses from casjaysdev/go:latest.
# @@Resource         :  AI.md PART 2
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - - -
VERSION="202612022328-git"

set -eo pipefail

script_dir="$(cd -- "${BASH_SOURCE[0]%/*}" && pwd)"
project_dir="$(cd -- "${script_dir}/.." && pwd)"
project_tmp_root="${PROJECT_TMP_DIR:-${TMPDIR:-${HOME:-/tmp}/.local/tmp}/apimgr/zipcodes}"
report_dir=

if [[ "${project_tmp_root}" != /* ]]; then
  printf 'Error: PROJECT_TMP_DIR must be an absolute path.\n' >&2
  exit 64
fi

if ! command -v go-licenses >/dev/null 2>&1; then
  printf 'Error: go-licenses is unavailable; run this script inside casjaysdev/go:latest.\n' >&2
  exit 69
fi

mkdir -p "${project_tmp_root}/runs"
report_dir="$(mktemp -d "${project_tmp_root}/runs/zipcodes-licenses-XXXXXX")"
chmod 0700 "${report_dir}"

__cleanup() {
  if [[ -n "${report_dir}" && -d "${report_dir}" ]]; then
    rm -r -- "${report_dir}"
  fi
}
trap '__cleanup' EXIT

cd -- "${project_dir}"

ignore_args=()
override_csv="${report_dir}/overrides.csv"
: >"${override_csv}"
override_file="${project_dir}/.github/license-overrides.txt"
if [[ -f "${override_file}" ]]; then
  while IFS= read -r override_line || [[ -n "${override_line}" ]]; do
    read -r module spdx reviewer_note <<<"${override_line}"
    if [[ -z "${module}" || "${module}" == \#* ]]; then
      continue
    fi
    if [[ -z "${spdx}" || -z "${reviewer_note}" || "${module}" == *,* || "${spdx}" == *,* ]]; then
      printf 'Error: malformed license override in %s.\n' "${override_file##*/}" >&2
      exit 65
    fi
    ignore_args+=(--ignore "${module}")
    printf '%s,%s\n' "${module}" "${spdx}" >>"${override_csv}"
  done <"${override_file}"
fi

printf 'Scanning shipped dependencies with %s...\n' "${VERSION}"
licenses="$(go-licenses csv ./src/... "${ignore_args[@]}")"
if [[ -s "${override_csv}" ]]; then
  licenses+=$'\n'"$(<"${override_csv}")"
fi
if grep -qiE 'GPL|AGPL|LGPL' <<<"${licenses}"; then
  printf 'Error: a copyleft license was found. Review the dependency and its integration.\n' >&2
  exit 1
fi

project_module="$(awk '$1 == "module" { print $2; exit }' "${project_dir}/go.mod")"
missing_attributions=()
license_mismatches=()
while IFS=, read -r module license_url license _; do
  if [[ -z "${module}" || "${module}" == "${project_module}" || "${module}" == "${project_module}/"* ]]; then
    continue
  fi
  if [[ -z "${license}" ]]; then
    license="${license_url}"
  fi
  attribution="$(grep -F "| \`${module}\` |" "${project_dir}/LICENSE.md" || true)"
  if [[ -z "${attribution}" ]]; then
    missing_attributions+=("${module},${license_url},${license}")
  elif [[ -n "${license}" ]] && ! grep -Fq "| ${license} |" <<<"${attribution}"; then
    license_mismatches+=("${module}: expected ${license}; ${attribution}")
  fi
done <<<"${licenses}"
if ((${#missing_attributions[@]} > 0 || ${#license_mismatches[@]} > 0)); then
  if ((${#missing_attributions[@]} > 0)); then
    printf 'Error: dependencies missing from LICENSE.md (module, license URL, SPDX):\n' >&2
    printf '  %s\n' "${missing_attributions[@]}" >&2
  fi
  if ((${#license_mismatches[@]} > 0)); then
    printf 'Error: LICENSE.md SPDX identifiers do not match the scanner:\n' >&2
    printf '  %s\n' "${license_mismatches[@]}" >&2
  fi
  exit 1
fi

printf '%s\n' "${licenses}" >"${report_dir}/licenses.csv"
go-licenses save ./src/... "${ignore_args[@]}" --save_path="${report_dir}/third_party_licenses"

printf 'All scanned licenses passed. The generated report and notices are temporary.\n'
cat -- "${report_dir}/licenses.csv"
