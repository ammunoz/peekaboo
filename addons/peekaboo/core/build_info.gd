extends RefCounted

# Build identity for the addon. `git archive` substitutes COMMIT through the
# export-subst attribute in .gitattributes; a working copy or a tree archive
# keeps the placeholder and reports "dev".
const COMMIT := "$Format:%H$"

static func commit_value(raw: String) -> String:
	if raw.is_empty() or raw.begins_with("$"):
		return "dev"
	return raw

static func commit() -> String:
	return commit_value(COMMIT)
