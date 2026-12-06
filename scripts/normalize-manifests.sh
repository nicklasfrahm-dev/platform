#!/usr/bin/env bash
# Replaces the values of labels that change with every chart or image version
# in rendered manifests, so that render diffs only show meaningful changes.
#
# Usage: helm template ... | scripts/normalize-manifests.sh
set -euo pipefail

sed -E 's#^([[:space:]]*)("?)(helm\.sh/chart|app\.kubernetes\.io/version)("?):.*$#\1\2\3\4: "OMITTED_FOR_BREVITY"#'
