#!/usr/bin/env bash
# Renders every Argo CD release affected by the changes between <base-ref> and
# the working tree the same way charts/argocd-apps does, and prints a Markdown
# report with one collapsible diff per release. Version labels are normalized
# by scripts/normalize-manifests.sh to keep the diffs brief. Exits non-zero if
# a release fails to render in the working tree.
#
# Usage: scripts/diff-releases.sh <base-ref>
set -euo pipefail

base_ref="${1:?usage: $0 <base-ref>}"

head="$(git rev-parse --show-toplevel)"
work="$(mktemp -d)"
base="$work/base"
trap 'rm -rf "$work"' EXIT

# Only extract the paths needed for rendering, which also avoids checking out
# git-crypt encrypted files.
mkdir "$base"
git -C "$head" archive "$base_ref" deploy charts | tar -x -C "$base"

mapfile -t changed < <(
  cd "$head"
  git diff --name-only "$base_ref" -- deploy charts
  git ls-files --others --exclude-standard -- deploy charts
)

mapfile -t releases < <(
  for root in "$base" "$head"; do
    (cd "$root" && find deploy/clusters -mindepth 3 -maxdepth 3 -name '*.yml')
  done | sort -u
)

# Returns 0 if any changed file starts with one of the given path prefixes.
is_affected() {
  local file prefix
  for file in "${changed[@]}"; do
    for prefix in "$@"; do
      [[ "$file" == "$prefix"* ]] && return 0
    done
  done
  return 1
}

# Prints the merged argocd-apps values of a cluster, which hold the chart
# repository and the domain passed to every release.
argocd_apps_values() {
  local root="$1" cluster="$2"
  local file files=()
  for file in \
    "$root/charts/argocd-apps/values.yaml" \
    "$root/deploy/services/argocd-apps/00-base.yml" \
    "$root/deploy/services/argocd-apps/10-env-${cluster%%-*}.yml" \
    "$root/deploy/services/argocd-apps/20-cluster-$cluster.yml"; do
    [[ -s "$file" ]] && files+=("$file")
  done
  # shellcheck disable=SC2016 # $item is a yq variable.
  yq eval-all '. as $item ireduce ({}; . * ($item // {}))' "${files[@]}"
}

declare -A built
# Renders a release from the checkout at <root>. Prints nothing if the release
# does not exist there.
render() {
  local root="$1" cluster="$2" tenant="$3" release="$4"
  local file="$root/deploy/clusters/$cluster/$tenant/$release.yml"
  [[ -f "$file" ]] || return 0

  local environment="${cluster%%-*}" location="${cluster##*-}"
  local name tag settings
  name="$(yq '.chart.name' "$file")"
  tag="$(yq '.chart.tag' "$file")"
  settings="$(argocd_apps_values "$root" "$cluster")"

  # Prefer the chart in the checkout if it matches the deployed version, as
  # chart bumps are only published to the registry after they are merged.
  local chart=("oci://$(yq '.chart.repository' <<<"$settings")/$name" --version "$tag")
  local source="$root/charts/$name"
  if [[ -f "$source/Chart.yaml" && "$(yq '.version' "$source/Chart.yaml")" == "$tag" ]]; then
    if [[ -z "${built[$source]:-}" ]]; then
      local log
      if ! log="$(helm dependency build "$source" 2>&1)"; then
        echo "$log" >&2
        return 1
      fi
      built[$source]=1
    fi
    chart=("$source")
  fi

  local values=()
  for file in \
    "$root/deploy/services/$release/00-base.yml" \
    "$root/deploy/services/$release/10-env-$environment.yml" \
    "$root/deploy/services/$release/20-cluster-$cluster.yml" \
    "$root/deploy/services/$release/30-tenant-$tenant.yml" \
    "$root/deploy/clusters/$cluster/$tenant/$release.yml"; do
    [[ -f "$file" ]] && values+=(--values "$file")
  done

  cat >"$work/platform.yaml" <<EOF
platform:
  cluster: "$cluster"
  environment: "$environment"
  location: "$location"
  tenant: "$tenant"
  domain: "$(yq '.domain' <<<"$settings")"
global:
  platform:
    cluster: "$cluster"
EOF

  helm template "$release" "${chart[@]}" \
    --namespace "$tenant" \
    --include-crds \
    "${values[@]}" \
    --values "$work/platform.yaml"
}

# Renders a release into <output>, replacing the manifests with the error if
# rendering fails.
render_to() {
  local output="$1"
  shift
  if ! render "$@" >"$output.raw" 2>"$output.err"; then
    {
      echo "# helm template failed:"
      sed 's/^/# /' "$output.err"
    } >"$output"
    return 1
  fi
  "$head/scripts/normalize-manifests.sh" <"$output.raw" >"$output"
}

failed=0
for path in "${releases[@]}"; do
  IFS=/ read -r _ _ cluster tenant file <<<"$path"
  release="${file%.yml}"

  prefixes=("$path" "deploy/services/$release/" "deploy/services/argocd-apps/" "charts/argocd-apps/values.yaml")
  for root in "$base" "$head"; do
    [[ -f "$root/$path" ]] && prefixes+=("charts/$(yq '.chart.name' "$root/$path")/")
  done
  is_affected "${prefixes[@]}" || continue

  id="$cluster/$tenant/$release"
  render_to "$work/before.yaml" "$base" "$cluster" "$tenant" "$release" || true
  render_to "$work/after.yaml" "$head" "$cluster" "$tenant" "$release" || failed=1

  status=0
  diff -u --label "before/$id" --label "after/$id" "$work/before.yaml" "$work/after.yaml" >"$work/release.diff" || status=$?
  ((status == 0)) && continue
  ((status > 1)) && exit "$status"

  stats="$(awk 'NR > 2 && /^\+/ { a++ } NR > 2 && /^-/ { d++ } END { printf "+%d / -%d", a, d }' "$work/release.diff")"
  echo "<details>"
  echo "<summary><code>$id ($stats)</code></summary>"
  echo ""
  echo '````diff'
  cat "$work/release.diff"
  echo '````'
  echo ""
  echo "</details>"
  echo ""
done

exit "$failed"
