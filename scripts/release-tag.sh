#!/usr/bin/env bash
# Tag the commit being released (R-6.10.41).
#
# Usage: release-tag.sh <owner/repo> <version> <commit>
#
# Prints one line for $GITHUB_OUTPUT: tagged=true, or tagged=false when GitHub
# refused the tag (HTTP 403) and main has moved past <commit>. GitHub does so
# now and then for a commit that is no longer the tip of main; the newer
# commit's release takes the version and contains this commit, so this run
# ends without publishing. What GitHub decides it by is not known: tags of
# older commits whose workflow files differ from the tip's were accepted too.
# Fails on any other refusal, and on a 403 for the tip of main, which no newer
# release would contain.
set -euo pipefail

if [ "$#" -ne 3 ]; then
    echo "usage: release-tag.sh <owner/repo> <version> <commit>" >&2
    exit 2
fi

repo=$1
version=$2
commit=$3

if answer=$(gh api "repos/$repo/git/refs" -f "ref=refs/tags/$version" -f "sha=$commit" 2>&1); then
    echo "tagged=true"
    exit 0
fi
echo "$answer" >&2
if ! grep -q 'HTTP 403' <<< "$answer"; then
    exit 1
fi

tip=$(gh api "repos/$repo/commits/main" --jq .sha)
if [ "$tip" = "$commit" ]; then
    echo "release-tag: GitHub refused $version on $commit, the tip of main" >&2
    exit 1
fi
echo "::notice::GitHub refused the tag $version on $commit; main is at $tip, whose release contains it" >&2
echo "tagged=false"
