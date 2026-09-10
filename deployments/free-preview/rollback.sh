#!/usr/bin/env bash
set -Eeuo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
previous_file="${script_dir}/.releases/previous"

if [[ ! -f "${previous_file}" ]]; then
  echo "No previous release has been recorded." >&2
  exit 1
fi

previous_tag="$(tr -d '\r\n' < "${previous_file}")"
if [[ -z "${previous_tag}" || ! "${previous_tag}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "The recorded previous release tag is invalid." >&2
  exit 1
fi

echo "Rolling back application containers to '${previous_tag}'."
echo "Database migrations are not rolled back automatically."
exec "${script_dir}/deploy.sh" --tag "${previous_tag}"
