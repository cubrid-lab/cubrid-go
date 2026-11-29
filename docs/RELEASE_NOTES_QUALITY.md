# Release notes quality

Use this repository's own versioned `docs/releases/vX.Y.Z.md` descriptions as the editorial source. Run `python3 scripts/release_notes_quality.py` and `python3 -m unittest discover -s scripts -p test_release_notes_quality.py -v` before reviewing a candidate.

## Write for users

- Lead with one or two sentences naming a concrete outcome and any required user action. For documentation-only changes, explicitly say runtime behavior is unchanged only when verified.
- Call out upgrade, security, support and migration implications first, especially **Go module import path, minimum Go version, database/sql and GORM behavior, verified CUBRID broker compatibility**. Never infer compatibility from a green unit test alone.
- Use only applicable, nonempty `###` categories such as Compatibility, Upgrade notes, Features, Bug Fixes, Documentation, CI and Tests. Describe outcomes rather than copying raw commit subjects.
- Combine duplicate descriptions of one change. Include direct implementing PR/commit links and verified human credits inline. An issue reporter is not necessarily the author; verify first-contribution claims separately. Do not label bot-authored work as human.
- Finish with exactly one version-correct Full Changelog link. The first tag may link its commit list. Preserve exact release-version provenance rather than inventing missing versions or silently changing tags.

## Review and publication safeguards

The read-only CI gate checks Markdown structure, summaries, obvious duplicates, raw generated bullets and links. It cannot prove factual correctness, semantics, author identity or GitHub body equality; review these manually against the tagged code and release history.

Historical release-note checks on push and manual dispatch validate the source with read-only permissions. Publication is a separate maintainer action.

### Correct an existing public body

Use a maintainer account already authorized to edit releases. Obtain independent approval for the exact reviewed main commit, tag, replacement body and SHA-256 digest of the reviewed current public body. Arrange exclusive editing of that release with other maintainers and automation for the whole procedure. Stop if exclusivity, approval or a durable backup is unavailable.

For one tag, run the following in Bash. Set `tag` to the approved tag, `source_commit` to the approved full SHA on main `expected_body_sha256` to that independently reviewed current-body digest, and `backup_dir` to a new, durable directory for this operation. Retain its contents with the change record.

```bash
set -euo pipefail
repo=cubrid-lab/cubrid-go
: "${tag:?}" "${source_commit:?}" "${expected_body_sha256:?}" "${backup_dir:?}"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ "$source_commit" =~ ^[0-9a-f]{40}$ ]]
mkdir -m 700 "$backup_dir"
git fetch origin main
git merge-base --is-ancestor "$source_commit" origin/main
note="docs/releases/$tag.md"
git show "$source_commit:$note" > "$backup_dir/reviewed.md"
git diff --exit-code "$source_commit" origin/main -- "$note"
gh api "repos/$repo/releases/tags/$tag" > "$backup_dir/before.json"
jq -e --arg tag "$tag" '.tag_name == $tag and (.draft | not)' "$backup_dir/before.json" >/dev/null
reviewed_digest=$(jq -j '.body // ""' "$backup_dir/before.json" | sha256sum | cut -d' ' -f1)
[[ "$reviewed_digest" == "$expected_body_sha256" ]]
id=$(jq -er '.id' "$backup_dir/before.json")
url="repos/$repo/releases/$id"
fields='{id,tag_name,name,target_commitish,draft,prerelease,created_at,published_at,assets:[.assets[]|{id,name,size,digest}]}'
gh api "$url" > "$backup_dir/current.json"
jq -S "$fields + {body,updated_at}" "$backup_dir/before.json" > "$backup_dir/baseline.json"
jq -S "$fields + {body,updated_at}" "$backup_dir/current.json" | diff - "$backup_dir/baseline.json"
if ! jq -e --rawfile body "$backup_dir/reviewed.md" '.body == $body' "$backup_dir/current.json" >/dev/null; then
  jq -n --rawfile body "$backup_dir/reviewed.md" '{body:$body}' |
    gh api --method PATCH "$url" --input - > "$backup_dir/reply.json"
fi
gh api "$url" > "$backup_dir/after.json"
jq -e --rawfile body "$backup_dir/reviewed.md" '.body == $body' "$backup_dir/after.json" >/dev/null
diff <(jq -S "$fields" "$backup_dir/before.json") <(jq -S "$fields" "$backup_dir/after.json")
```

If the write or readback is interrupted, inspect the live release before any retry. Keep the backup and investigate any mismatch with the maintainer. Avoid an automatic rollback which could overwrite another editor's changes.

Tracked in #80.
